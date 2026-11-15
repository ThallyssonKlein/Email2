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

	"github.com/anthropics/anthropic-sdk-go/v2"
)

const usage = `uso: email2 <comando> [-config config.yaml] [flags]

comandos:
  auth       autoriza o acesso ao Gmail (uma vez) e salva token.json
  fetch      baixa todos os emails que ainda não estão em data/emails
  classify   envia os emails não classificados para o Haiku via Message Batches
             -no-wait       só envia; não espera os resultados
             -retry-failed  reenvia emails cuja classificação falhou (recusa, JSON inválido)
  collect    baixa os resultados dos batches terminados   (-wait: espera todos)
  apply      aplica as labels no Gmail                    (-dry-run: só mostra)
  run        fetch + classify + espera + apply
  status     mostra o progresso`

func main() {
	log.SetFlags(log.Ltime)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	cfgPath := fs.String("config", "config.yaml", "arquivo de configuração")
	var noWait, retryFailed, wait, dryRun *bool
	switch cmd {
	case "classify", "run":
		noWait = fs.Bool("no-wait", false, "não esperar os batches terminarem")
		retryFailed = fs.Bool("retry-failed", false, "reenviar classificações que falharam")
	case "collect":
		wait = fs.Bool("wait", false, "esperar todos os batches terminarem")
	case "apply":
		dryRun = fs.Bool("dry-run", false, "só mostrar o que seria aplicado")
	}
	if cmd == "run" {
		dryRun = fs.Bool("dry-run", false, "não aplicar as labels no Gmail no final")
	}
	_ = fs.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cmd, *cfgPath, noWait, retryFailed, wait, dryRun); err != nil {
		log.Fatalf("erro: %v", err)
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
	client := anthropic.NewClient()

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

	fmt.Printf("versão da config:        %s\n", version)
	fmt.Printf("emails baixados:         %d\n", len(emailIDs))
	fmt.Printf("classificados:           %d (%d sem nenhuma label)\n", classified, none)
	fmt.Printf("falharam:                %d (use classify -retry-failed)\n", failed)
	fmt.Printf("de config antiga:        %d (serão reclassificados)\n", stale)
	fmt.Printf("aplicados no Gmail:      %d\n", applied)
	fmt.Printf("batches pendentes:       %d\n", pending)
	fmt.Printf("tokens (entrada/saída):  %d / %d\n", inTok, outTok)
	names := cfg.LabelNames()
	sort.SliceStable(names, func(i, j int) bool { return counts[names[i]] > counts[names[j]] })
	fmt.Println("\nlabels:")
	for _, n := range names {
		fmt.Printf("  %-30s %d\n", n, counts[n])
	}
	return nil
}
