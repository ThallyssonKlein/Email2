package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	gopt "google.golang.org/api/option"
)

func oauthConfig(credsPath string) (*oauth2.Config, error) {
	b, err := os.ReadFile(credsPath)
	if err != nil {
		return nil, fmt.Errorf("reading %s (create an OAuth client of type \"Desktop app\" in the Google Cloud Console and download the JSON): %w", credsPath, err)
	}
	// gmail.modify: read messages and add labels. It cannot permanently delete mail.
	return google.ConfigFromJSON(b, gmail.GmailModifyScope)
}

// runAuth does the OAuth "installed app" flow with a loopback redirect + PKCE
// and saves the token (with refresh token) to cfg.TokenFile.
func runAuth(ctx context.Context, cfg *Config) error {
	conf, err := oauthConfig(cfg.CredentialsFile)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	conf.RedirectURL = fmt.Sprintf("http://%s/callback", ln.Addr().String())

	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return err
	}
	state := hex.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()
	authURL := conf.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce, oauth2.S256ChallengeOption(verifier))

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		switch {
		case q.Get("state") != state:
			http.Error(w, "invalid state", http.StatusBadRequest)
			trySend(errCh, errors.New("invalid OAuth state"))
		case q.Get("error") != "":
			http.Error(w, "authorization denied", http.StatusBadRequest)
			trySend(errCh, fmt.Errorf("authorization denied: %s", q.Get("error")))
		default:
			fmt.Fprintln(w, "Authorized! You can close this tab and go back to the terminal.")
			trySend(codeCh, q.Get("code"))
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	fmt.Printf("Open this URL in your browser to authorize access to Gmail:\n\n%s\n\n", authURL)
	_ = exec.Command("xdg-open", authURL).Start()

	var code string
	select {
	case code = <-codeCh:
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
	tok, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return fmt.Errorf("exchanging code for token: %w", err)
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfg.TokenFile, b, 0o600); err != nil {
		return err
	}
	fmt.Printf("Token saved to %s\n", cfg.TokenFile)
	return nil
}

func trySend[T any](ch chan T, v T) {
	select {
	case ch <- v:
	default:
	}
}

// Gmail API limits (https://developers.google.com/workspace/gmail/api/reference/quota):
// 6,000 quota units per user per minute (100 per second). Each method costs a
// fixed number of units, so the shared limiter is counted in units, not
// requests. We stay slightly below the documented limit: burst plus one minute
// of refill is 5,500 units.
const (
	gmailUnitsPerSecond = 90
	gmailBurstUnits     = 100 // must cover the most expensive call

	gmailCostMessagesList = 5
	gmailCostMessagesGet  = 60 // format=full
	gmailCostLabelsList   = 1
	gmailCostLabelsCreate = 5
	gmailCostBatchModify  = 50

	gmailListPageSize      = 500  // messages.list maxResults
	gmailBatchModifyMaxIDs = 1000 // ids accepted by one messages.batchModify

	// Retry policy: every attempt (including retries) passes through the limiter.
	gmailMaxRetries     = 6
	gmailInitialBackoff = time.Second
	gmailMaxBackoff     = time.Minute
	gmailCallTimeout    = 10 * time.Minute // total time for one call, retries included

	// Bounds on in-flight requests, on top of the rate limiter.
	maxConcurrentApplies = 4
)

// gmailClient wraps the Gmail service with the single rate limiter shared by
// every goroutine that calls the API.
type gmailClient struct {
	svc     *gmail.Service
	limiter *rate.Limiter
}

func newGmail(ctx context.Context, cfg *Config) (*gmailClient, error) {
	conf, err := oauthConfig(cfg.CredentialsFile)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(cfg.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s (run `email2 auth` first): %w", cfg.TokenFile, err)
	}
	tok := &oauth2.Token{}
	if err := json.Unmarshal(b, tok); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", cfg.TokenFile, err)
	}
	svc, err := gmail.NewService(ctx, gopt.WithHTTPClient(conf.Client(ctx, tok)))
	if err != nil {
		return nil, err
	}
	return &gmailClient{
		svc:     svc,
		limiter: rate.NewLimiter(rate.Limit(gmailUnitsPerSecond), gmailBurstUnits),
	}, nil
}

// call runs one Gmail request costing `cost` quota units. Each attempt waits
// on the shared limiter; rate-limit and server errors are retried honoring
// Retry-After (or exponential backoff with jitter), up to gmailMaxRetries
// attempts and gmailCallTimeout in total.
func (c *gmailClient) call(ctx context.Context, cost int, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, gmailCallTimeout)
	defer cancel()
	backoff := gmailInitialBackoff
	for attempt := 0; ; attempt++ {
		if err := c.limiter.WaitN(ctx, cost); err != nil {
			return fmt.Errorf("waiting for rate limit: %w", err)
		}
		err := fn(ctx)
		if err == nil || attempt >= gmailMaxRetries || !retryableGmail(err) {
			return err
		}
		wait := jitter(backoff)
		var gerr *googleapi.Error
		if errors.As(err, &gerr) {
			if ra, ok := parseRetryAfter(gerr.Header, time.Now()); ok {
				wait = ra
			}
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return err
		}
		backoff = min(backoff*2, gmailMaxBackoff)
	}
}

func retryableGmail(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var gerr *googleapi.Error
	if !errors.As(err, &gerr) {
		return true // network error
	}
	switch gerr.Code {
	case 429, 500, 502, 503, 504:
		return true
	case 403:
		for _, e := range gerr.Errors {
			if e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded" {
				return true
			}
		}
	}
	return false
}

// runFetch downloads every message matching cfg.Gmail.Query that isn't on disk yet.
func runFetch(ctx context.Context, cfg *Config, store *Store) error {
	gc, err := newGmail(ctx, cfg)
	if err != nil {
		return err
	}

	log.Printf("listing messages (query=%q)...", cfg.Gmail.Query)
	var ids []string
	call := gc.svc.Users.Messages.List("me").MaxResults(gmailListPageSize).IncludeSpamTrash(cfg.Gmail.IncludeSpamTrash).Fields("messages(id),nextPageToken")
	if cfg.Gmail.Query != "" {
		call = call.Q(cfg.Gmail.Query)
	}
	pageToken := ""
	for page := 1; ; page++ {
		var resp *gmail.ListMessagesResponse
		err := gc.call(ctx, gmailCostMessagesList, func(ctx context.Context) (err error) {
			resp, err = call.PageToken(pageToken).Context(ctx).Do()
			return err
		})
		if err != nil {
			return fmt.Errorf("listing messages: %w", err)
		}
		for _, m := range resp.Messages {
			ids = append(ids, m.Id)
		}
		if page%10 == 0 {
			log.Printf("  %d messages listed", len(ids))
		}
		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}

	var missing []string
	for _, id := range ids {
		if !store.HasEmail(id) {
			missing = append(missing, id)
		}
	}
	log.Printf("%d messages in total, %d already downloaded, %d to download", len(ids), len(ids)-len(missing), len(missing))
	if len(missing) == 0 {
		return nil
	}

	// Each goroutine writes only to its own errs slot. Item failures are
	// collected instead of cancelling the group: one bad message must not
	// abort a download of thousands, and a rerun resumes from disk.
	var done atomic.Int64
	errs := make([]error, len(missing))
	var g errgroup.Group
	g.SetLimit(cfg.Gmail.Concurrency)
	for i, id := range missing {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			var m *gmail.Message
			err := gc.call(ctx, gmailCostMessagesGet, func(ctx context.Context) (err error) {
				m, err = gc.svc.Users.Messages.Get("me", id).Format("full").Context(ctx).Do()
				return err
			})
			if err == nil {
				err = store.SaveEmail(parseMessage(m))
			}
			if err != nil {
				errs[i] = fmt.Errorf("message %s: %w", id, err)
				if ctx.Err() == nil {
					log.Printf("  error on %s: %v", id, err)
				}
				return nil
			}
			if n := done.Add(1); n%250 == 0 {
				log.Printf("  %d/%d downloaded", n, len(missing))
			}
			return nil
		})
	}
	_ = g.Wait() // goroutines never return an error; see above
	failed, first := 0, error(nil)
	for _, err := range errs {
		if err != nil {
			failed++
			if first == nil {
				first = err
			}
		}
	}
	log.Printf("download finished: %d downloaded, %d failed (run fetch again to retry the missing ones)", done.Load(), failed)
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d messages failed; first error: %w", failed, first)
	}
	return nil
}

// ensureLabels creates any configured label missing in Gmail and returns
// config label name -> Gmail label ID.
func ensureLabels(ctx context.Context, gc *gmailClient, cfg *Config) (map[string]string, error) {
	var resp *gmail.ListLabelsResponse
	err := gc.call(ctx, gmailCostLabelsList, func(ctx context.Context) (err error) {
		resp, err = gc.svc.Users.Labels.List("me").Context(ctx).Do()
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("listing Gmail labels: %w", err)
	}
	existing := map[string]string{} // lowercase name -> id (Gmail names are case-insensitive)
	system := map[string]bool{}
	for _, l := range resp.Labels {
		if l.Type == "system" {
			// INBOX, SPAM, TRASH, CATEGORY_*...: never reuse these, or a label
			// named "Spam" or "Trash" would move mail to spam/trash.
			system[strings.ToLower(l.Name)] = true
			continue
		}
		existing[strings.ToLower(l.Name)] = l.Id
	}
	ensure := func(name string) (string, error) {
		if system[strings.ToLower(name)] {
			return "", fmt.Errorf("label %q has the name of a Gmail system label; rename it or use label_prefix", name)
		}
		if id, ok := existing[strings.ToLower(name)]; ok {
			return id, nil
		}
		var created *gmail.Label
		err := gc.call(ctx, gmailCostLabelsCreate, func(ctx context.Context) (err error) {
			created, err = gc.svc.Users.Labels.Create("me", &gmail.Label{
				Name:                  name,
				LabelListVisibility:   "labelShow",
				MessageListVisibility: "show",
			}).Context(ctx).Do()
			return err
		})
		if err != nil {
			return "", fmt.Errorf("creating label %q: %w", name, err)
		}
		log.Printf("label created in Gmail: %s", name)
		existing[strings.ToLower(name)] = created.Id
		return created.Id, nil
	}

	// Gmail nests labels by name: "AI/Finance/Invoices" only shows under
	// AI > Finance if "AI" and "AI/Finance" exist, so create parents first.
	ensurePath := func(full string) (string, error) {
		parts := strings.Split(full, "/")
		for i := 1; i < len(parts); i++ {
			if _, err := ensure(strings.Join(parts[:i], "/")); err != nil {
				return "", err
			}
		}
		return ensure(full)
	}
	prefix := cfg.Gmail.LabelPrefix
	out := map[string]string{}
	for _, l := range cfg.Labels {
		id, err := ensurePath(prefix + l.Name)
		if err != nil {
			return nil, err
		}
		out[l.Name] = id
	}
	return out, nil
}

// runApply adds the classified labels to the messages in Gmail.
func runApply(ctx context.Context, cfg *Config, store *Store, dryRun bool) error {
	version := cfg.Version()
	ids, err := store.ResultIDs()
	if err != nil {
		return err
	}
	byLabel := map[string][]string{}
	var toMark []*Result
	for _, id := range ids {
		r, err := store.LoadResult(id)
		if err != nil {
			return err
		}
		if r == nil || r.Version != version || r.Error != "" || r.Applied {
			continue
		}
		for _, l := range r.Labels {
			byLabel[l] = append(byLabel[l], r.ID)
		}
		toMark = append(toMark, r)
	}
	if len(toMark) == 0 {
		log.Printf("nothing to apply")
		return nil
	}
	names := make([]string, 0, len(byLabel))
	for n := range byLabel {
		names = append(names, n)
	}
	sort.Strings(names)
	log.Printf("%d classified emails not yet applied in Gmail:", len(toMark))
	for _, n := range names {
		log.Printf("  %-30s %d", cfg.Gmail.LabelPrefix+n, len(byLabel[n]))
	}
	if dryRun {
		log.Printf("dry-run: nothing was changed in Gmail")
		return nil
	}

	gc, err := newGmail(ctx, cfg)
	if err != nil {
		return err
	}
	labelIDs, err := ensureLabels(ctx, gc, cfg)
	if err != nil {
		return err
	}
	// Chunks are independent batchModify calls, so they run concurrently,
	// bounded by maxConcurrentApplies and paced by the shared limiter.
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentApplies)
	for _, n := range names {
		msgIDs := byLabel[n]
		for start := 0; start < len(msgIDs); start += gmailBatchModifyMaxIDs {
			chunk := msgIDs[start:min(start+gmailBatchModifyMaxIDs, len(msgIDs))]
			g.Go(func() error {
				err := gc.call(gctx, gmailCostBatchModify, func(ctx context.Context) error {
					return gc.svc.Users.Messages.BatchModify("me", &gmail.BatchModifyMessagesRequest{
						Ids:         chunk,
						AddLabelIds: []string{labelIDs[n]},
					}).Context(ctx).Do()
				})
				if err != nil {
					return fmt.Errorf("applying label %q: %w", n, err)
				}
				log.Printf("applied %s to %d emails", cfg.Gmail.LabelPrefix+n, len(chunk))
				return nil
			})
		}
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, r := range toMark {
		r.Applied = true
		if err := store.SaveResult(r); err != nil {
			return err
		}
	}
	return nil
}
