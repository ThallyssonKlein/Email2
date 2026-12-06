// email2 downloads your Gmail, classifies each email into the labels you
// configure using Claude Haiku (Message Batches API), and applies the labels.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sort"
	"syscall"
)

const usage = `usage: email2 <command> [-config config.yaml] [flags]

commands:
  auth       authorize access to Gmail (once) and save token.json
  fetch      download every email that is not yet in data/emails
  classify   send unclassified emails to Haiku through Message Batches
             -no-wait       only submit; do not wait for the results
             -retry-failed  resubmit emails whose classification failed (refusal, invalid JSON)
  collect    download the results of finished batches    (-wait: wait for all)
  apply      apply the labels in Gmail                   (-dry-run: only show)
  run        fetch + classify + wait + apply
  status     show progress`

func main() {
	log.SetFlags(log.Ltime)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	cfgPath := fs.String("config", "config.yaml", "configuration file")
	var noWait, retryFailed, wait, dryRun *bool
	switch cmd {
	case "classify", "run":
		noWait = fs.Bool("no-wait", false, "do not wait for the batches to finish")
		retryFailed = fs.Bool("retry-failed", false, "resubmit classifications that failed")
	case "collect":
		wait = fs.Bool("wait", false, "wait for all batches to finish")
	case "apply":
		dryRun = fs.Bool("dry-run", false, "only show what would be applied")
	}
	if cmd == "run" {
		dryRun = fs.Bool("dry-run", false, "do not apply the labels in Gmail at the end")
	}
	_ = fs.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cmd, *cfgPath, noWait, retryFailed, wait, dryRun); err != nil {
		log.Fatalf("error: %v", err)
	}
}

func run(ctx context.Context, cmd, cfgPath string, noWait, retryFailed, wait, dryRun *bool) error {
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return err
	}
	// Reads ANTHROPIC_API_KEY (or an `ant auth login` profile).
	client := newClaudeClient()

	switch cmd {
	case "auth":
		return runAuth(ctx, cfg)
	case "fetch":
		return runFetch(ctx, cfg, store)
	case "classify":
		if _, err := submitBatches(ctx, &client, cfg, store, *retryFailed); err != nil {
			return err
		}
		return collectBatches(ctx, &client, cfg, store, !*noWait)
	case "collect":
		return collectBatches(ctx, &client, cfg, store, *wait)
	case "apply":
		return runApply(ctx, cfg, store, *dryRun)
	case "run":
		if err := runFetch(ctx, cfg, store); err != nil {
			return err
		}
		if _, err := submitBatches(ctx, &client, cfg, store, *retryFailed); err != nil {
			return err
		}
		if *noWait {
			return nil
		}
		if err := collectBatches(ctx, &client, cfg, store, true); err != nil {
			return err
		}
		return runApply(ctx, cfg, store, *dryRun)
	case "status":
		return runStatus(cfg, store)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	return nil
}

func runStatus(cfg *Config, store *Store) error {
	version := cfg.Version()
	emailIDs, err := store.EmailIDs()
	if err != nil {
		return err
	}
	var classified, failed, stale, applied int
	var inTok, outTok int64
	counts := map[string]int{}
	none := 0
	for _, id := range emailIDs {
		r, err := store.LoadResult(id)
		if err != nil {
			return err
		}
		switch {
		case r == nil:
			continue
		case r.Version != version:
			stale++
			continue
		case r.Error != "":
			failed++
		default:
			classified++
			if len(r.Labels) == 0 {
				none++
			}
			for _, l := range r.Labels {
				counts[l]++
			}
		}
		if r.Applied {
			applied++
		}
		inTok += r.InputTokens
		outTok += r.OutputTokens
	}
	batches, err := store.Batches()
	if err != nil {
		return err
	}
	pending := 0
	for _, b := range batches {
		if !b.Done {
			pending++
		}
	}

	fmt.Printf("config version:          %s\n", version)
	fmt.Printf("emails downloaded:       %d\n", len(emailIDs))
	fmt.Printf("classified:              %d (%d with no label)\n", classified, none)
	fmt.Printf("failed:                  %d (use classify -retry-failed)\n", failed)
	fmt.Printf("from an old config:      %d (will be reclassified)\n", stale)
	fmt.Printf("applied in Gmail:        %d\n", applied)
	fmt.Printf("pending batches:         %d\n", pending)
	fmt.Printf("tokens (input/output):   %d / %d\n", inTok, outTok)
	names := cfg.LabelNames()
	sort.SliceStable(names, func(i, j int) bool { return counts[names[i]] > counts[names[j]] })
	fmt.Println("\nlabels:")
	for _, n := range names {
		fmt.Printf("  %-30s %d\n", n, counts[n])
	}
	return nil
}
