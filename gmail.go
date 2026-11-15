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
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	gopt "google.golang.org/api/option"
)

func oauthConfig(credsPath string) (*oauth2.Config, error) {
	b, err := os.ReadFile(credsPath)
	if err != nil {
		return nil, fmt.Errorf("lendo %s (crie um OAuth client do tipo \"Desktop app\" no Google Cloud Console e baixe o JSON): %w", credsPath, err)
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
			http.Error(w, "state inválido", http.StatusBadRequest)
			trySend(errCh, errors.New("state OAuth inválido"))
		case q.Get("error") != "":
			http.Error(w, "autorização negada", http.StatusBadRequest)
			trySend(errCh, fmt.Errorf("autorização negada: %s", q.Get("error")))
		default:
			fmt.Fprintln(w, "Autorizado! Pode fechar esta aba e voltar ao terminal.")
			trySend(codeCh, q.Get("code"))
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	fmt.Printf("Abra esta URL no navegador para autorizar o acesso ao Gmail:\n\n%s\n\n", authURL)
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
		return fmt.Errorf("trocando código por token: %w", err)
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfg.TokenFile, b, 0o600); err != nil {
		return err
	}
	fmt.Printf("Token salvo em %s\n", cfg.TokenFile)
	return nil
}

func trySend[T any](ch chan T, v T) {
	select {
	case ch <- v:
	default:
	}
}

func newGmail(ctx context.Context, cfg *Config) (*gmail.Service, error) {
	conf, err := oauthConfig(cfg.CredentialsFile)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(cfg.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("lendo %s (rode `email2 auth` primeiro): %w", cfg.TokenFile, err)
	}
	tok := &oauth2.Token{}
	if err := json.Unmarshal(b, tok); err != nil {
		return nil, fmt.Errorf("%s inválido: %w", cfg.TokenFile, err)
	}
	return gmail.NewService(ctx, gopt.WithHTTPClient(conf.Client(ctx, tok)))
}

// gmailRetry retries rate-limit and server errors with exponential backoff.
func gmailRetry(ctx context.Context, fn func() error) error {
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil || attempt >= 6 || !retryableGmail(err) {
			return err
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
		backoff *= 2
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
	srv, err := newGmail(ctx, cfg)
	if err != nil {
		return err
	}

	log.Printf("listando mensagens (query=%q)...", cfg.Gmail.Query)
	var ids []string
	call := srv.Users.Messages.List("me").MaxResults(500).IncludeSpamTrash(cfg.Gmail.IncludeSpamTrash).Fields("messages(id),nextPageToken")
	if cfg.Gmail.Query != "" {
		call = call.Q(cfg.Gmail.Query)
	}
	pageToken := ""
	for page := 1; ; page++ {
		var resp *gmail.ListMessagesResponse
		err := gmailRetry(ctx, func() (err error) {
			resp, err = call.PageToken(pageToken).Context(ctx).Do()
			return err
		})
		if err != nil {
			return fmt.Errorf("listando mensagens: %w", err)
		}
		for _, m := range resp.Messages {
			ids = append(ids, m.Id)
		}
		if page%10 == 0 {
			log.Printf("  %d mensagens listadas", len(ids))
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
	log.Printf("%d mensagens no total, %d já baixadas, %d para baixar", len(ids), len(ids)-len(missing), len(missing))
	if len(missing) == 0 {
		return nil
	}

	jobs := make(chan string)
	var done, failed atomic.Int64
	var wg sync.WaitGroup
	for range cfg.Gmail.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				var m *gmail.Message
				err := gmailRetry(ctx, func() (err error) {
					m, err = srv.Users.Messages.Get("me", id).Format("full").Context(ctx).Do()
					return err
				})
				if err == nil {
					err = store.SaveEmail(parseMessage(m))
				}
				if err != nil {
					if ctx.Err() == nil {
						log.Printf("  erro em %s: %v", id, err)
					}
					failed.Add(1)
					continue
				}
				if n := done.Add(1); n%250 == 0 {
					log.Printf("  %d/%d baixadas", n, len(missing))
				}
			}
		}()
	}
feed:
	for _, id := range missing {
		select {
		case jobs <- id:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	log.Printf("download concluído: %d baixadas, %d falharam (rode fetch de novo para tentar as que faltaram)", done.Load(), failed.Load())
	return ctx.Err()
}

// ensureLabels creates any configured label missing in Gmail and returns
// config label name -> Gmail label ID.
func ensureLabels(ctx context.Context, srv *gmail.Service, cfg *Config) (map[string]string, error) {
	var resp *gmail.ListLabelsResponse
	err := gmailRetry(ctx, func() (err error) {
		resp, err = srv.Users.Labels.List("me").Context(ctx).Do()
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("listando labels do Gmail: %w", err)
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
			return "", fmt.Errorf("label %q tem o nome de uma label de sistema do Gmail; renomeie ou use label_prefix", name)
		}
		if id, ok := existing[strings.ToLower(name)]; ok {
			return id, nil
		}
		var created *gmail.Label
		err := gmailRetry(ctx, func() (err error) {
			created, err = srv.Users.Labels.Create("me", &gmail.Label{
				Name:                  name,
				LabelListVisibility:   "labelShow",
				MessageListVisibility: "show",
			}).Context(ctx).Do()
			return err
		})
		if err != nil {
			return "", fmt.Errorf("criando label %q: %w", name, err)
		}
		log.Printf("label criada no Gmail: %s", name)
		existing[strings.ToLower(name)] = created.Id
		return created.Id, nil
	}

	// Gmail nests labels by name: "IA/Financeiro/Faturas" only shows under
	// IA > Financeiro if "IA" and "IA/Financeiro" exist, so create parents first.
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
		log.Printf("nada para aplicar")
		return nil
	}
	names := make([]string, 0, len(byLabel))
	for n := range byLabel {
		names = append(names, n)
	}
	sort.Strings(names)
	log.Printf("%d emails classificados ainda não aplicados no Gmail:", len(toMark))
	for _, n := range names {
		log.Printf("  %-30s %d", cfg.Gmail.LabelPrefix+n, len(byLabel[n]))
	}
	if dryRun {
		log.Printf("dry-run: nada foi alterado no Gmail")
		return nil
	}

	srv, err := newGmail(ctx, cfg)
	if err != nil {
		return err
	}
	labelIDs, err := ensureLabels(ctx, srv, cfg)
	if err != nil {
		return err
	}
	for _, n := range names {
		msgIDs := byLabel[n]
		for start := 0; start < len(msgIDs); start += 1000 { // batchModify takes up to 1000 IDs
			chunk := msgIDs[start:min(start+1000, len(msgIDs))]
			err := gmailRetry(ctx, func() error {
				return srv.Users.Messages.BatchModify("me", &gmail.BatchModifyMessagesRequest{
					Ids:         chunk,
					AddLabelIds: []string{labelIDs[n]},
				}).Context(ctx).Do()
			})
			if err != nil {
				return fmt.Errorf("aplicando label %q: %w", n, err)
			}
		}
		log.Printf("aplicada %s em %d emails", cfg.Gmail.LabelPrefix+n, len(msgIDs))
	}
	for _, r := range toMark {
		r.Applied = true
		if err := store.SaveResult(r); err != nil {
			return err
		}
	}
	return nil
}
