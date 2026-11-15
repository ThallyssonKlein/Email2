package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Email is the parsed form of a Gmail message that we keep on disk.
type Email struct {
	ID           string   `json:"id"`
	ThreadID     string   `json:"thread_id"`
	From         string   `json:"from"`
	To           string   `json:"to"`
	Cc           string   `json:"cc,omitempty"`
	Subject      string   `json:"subject"`
	Date         string   `json:"date"`
	InternalDate int64    `json:"internal_date"`
	Snippet      string   `json:"snippet"`
	Body         string   `json:"body"`
	GmailLabels  []string `json:"gmail_labels"`
}

// Result is the classification of one email.
type Result struct {
	ID           string    `json:"id"`
	Labels       []string  `json:"labels"`
	Version      string    `json:"version"`
	Error        string    `json:"error,omitempty"`
	ClassifiedAt time.Time `json:"classified_at"`
	Applied      bool      `json:"applied"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
}

// BatchRecord tracks a submitted Message Batch so we can collect it later.
type BatchRecord struct {
	ID        string    `json:"id"`
	Version   string    `json:"version"`
	CustomIDs []string  `json:"custom_ids"`
	CreatedAt time.Time `json:"created_at"`
	Done      bool      `json:"done"`
}

const (
	kindEmails  = "emails"
	kindResults = "results"
	kindBatches = "batches"
)

// Gmail message IDs and batch IDs are used as file names and as batch
// custom_ids, so they must match the custom_id pattern.
var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Store keeps one JSON file per email / result / batch under DataDir, which
// makes every step resumable: anything already on disk is skipped.
type Store struct{ dir string }

func OpenStore(dir string) (*Store, error) {
	for _, k := range []string{kindEmails, kindResults, kindBatches} {
		if err := os.MkdirAll(filepath.Join(dir, k), 0o700); err != nil {
			return nil, err
		}
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path(kind, id string) (string, error) {
	if !safeID.MatchString(id) {
		return "", fmt.Errorf("id inválido: %q", id)
	}
	return filepath.Join(s.dir, kind, id+".json"), nil
}

func (s *Store) has(kind, id string) bool {
	p, err := s.path(kind, id)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func (s *Store) ids(kind string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, kind))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		out = append(out, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) load(kind, id string, v any) (bool, error) {
	p, err := s.path(kind, id)
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("%s: %w", p, err)
	}
	return true, nil
}

// save writes atomically (temp file + rename) so a crash never leaves a
// half-written file that would later be mistaken for a finished one.
func (s *Store) save(kind, id string, v any) error {
	p, err := s.path(kind, id)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (s *Store) HasEmail(id string) bool        { return s.has(kindEmails, id) }
func (s *Store) EmailIDs() ([]string, error)    { return s.ids(kindEmails) }
func (s *Store) SaveEmail(e *Email) error       { return s.save(kindEmails, e.ID, e) }
func (s *Store) ResultIDs() ([]string, error)   { return s.ids(kindResults) }
func (s *Store) SaveResult(r *Result) error     { return s.save(kindResults, r.ID, r) }
func (s *Store) SaveBatch(b *BatchRecord) error { return s.save(kindBatches, b.ID, b) }

func (s *Store) LoadEmail(id string) (*Email, error) {
	e := &Email{}
	ok, err := s.load(kindEmails, id, e)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("email %s não encontrado", id)
	}
	return e, nil
}

// LoadResult returns nil (and no error) when the email has not been classified.
func (s *Store) LoadResult(id string) (*Result, error) {
	r := &Result{}
	ok, err := s.load(kindResults, id, r)
	if err != nil || !ok {
		return nil, err
	}
	return r, nil
}

func (s *Store) Batches() ([]*BatchRecord, error) {
	ids, err := s.ids(kindBatches)
	if err != nil {
		return nil, err
	}
	out := make([]*BatchRecord, 0, len(ids))
	for _, id := range ids {
		b := &BatchRecord{}
		if _, err := s.load(kindBatches, id, b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}
