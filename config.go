package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Label is one category the model can assign to an email.
type Label struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

type GmailConfig struct {
	// Gmail search query used to pick which emails to download ("" = all mail).
	Query            string `yaml:"query"`
	IncludeSpamTrash bool   `yaml:"include_spam_trash"`
	// Prefix added to every label created in Gmail, e.g. "AI/" -> "AI/Work".
	LabelPrefix string `yaml:"label_prefix"`
	// Parallel messages.get calls while downloading.
	Concurrency int `yaml:"concurrency"`
}

type ClaudeConfig struct {
	Model     string `yaml:"model"`
	Effort    string `yaml:"effort"`
	MaxTokens int64  `yaml:"max_tokens"`
	// Email bodies longer than this (in characters) are cut before being sent.
	MaxBodyChars int `yaml:"max_body_chars"`
	// Requests per Message Batch.
	BatchSize int `yaml:"batch_size"`
	// Free-form context about you that helps the classifier (optional).
	Instructions string `yaml:"instructions"`
}

type Config struct {
	Labels          []Label      `yaml:"labels"`
	Gmail           GmailConfig  `yaml:"gmail"`
	Claude          ClaudeConfig `yaml:"claude"`
	DataDir         string       `yaml:"data_dir"`
	CredentialsFile string       `yaml:"credentials_file"`
	TokenFile       string       `yaml:"token_file"`
}

func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s (copy config.example.yaml to config.yaml): %w", path, err)
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// defaultGmailConcurrency is the default number of parallel messages.get calls.
const defaultGmailConcurrency = 10

func (c *Config) applyDefaults() {
	if c.Gmail.Concurrency <= 0 {
		c.Gmail.Concurrency = defaultGmailConcurrency
	}
	if c.Claude.Model == "" {
		c.Claude.Model = "claude-haiku-5-5"
	}
	if c.Claude.Effort == "" {
		c.Claude.Effort = "low"
	}
	if c.Claude.MaxTokens <= 0 {
		c.Claude.MaxTokens = 2048
	}
	if c.Claude.MaxBodyChars == 0 {
		c.Claude.MaxBodyChars = 6000
	}
	if c.Claude.BatchSize <= 0 {
		c.Claude.BatchSize = 5000
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if c.CredentialsFile == "" {
		c.CredentialsFile = "credentials.json"
	}
	if c.TokenFile == "" {
		c.TokenFile = "token.json"
	}
}

func (c *Config) validate() error {
	if len(c.Labels) == 0 {
		return errors.New("config: define at least one label under `labels`")
	}
	seen := map[string]bool{}
	for i, l := range c.Labels {
		name := strings.TrimSpace(l.Name)
		if name == "" {
			return fmt.Errorf("config: labels[%d] has no name", i)
		}
		if !validLabelPath(name) {
			return fmt.Errorf("config: invalid label %q (sub-labels use \"Parent/Child\", with no empty parts)", name)
		}
		key := strings.ToLower(name)
		if seen[key] {
			return fmt.Errorf("config: duplicate label %q", name)
		}
		seen[key] = true
		c.Labels[i].Name = name
	}
	if p := c.Gmail.LabelPrefix; p != "" && !validLabelPath(strings.TrimSuffix(p, "/")) {
		return fmt.Errorf("config: invalid gmail.label_prefix %q", p)
	}
	switch c.Claude.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("config: invalid claude.effort %q (use low, medium, high, xhigh or max)", c.Claude.Effort)
	}
	if c.Claude.BatchSize > 100000 {
		return errors.New("config: claude.batch_size maximum is 100000")
	}
	return nil
}

// validLabelPath rejects names like "/X", "X/" or "A//B", which Gmail can't nest.
func validLabelPath(name string) bool {
	for _, seg := range strings.Split(name, "/") {
		if strings.TrimSpace(seg) == "" {
			return false
		}
	}
	return true
}

// LabelNames returns the configured label names in order.
func (c *Config) LabelNames() []string {
	out := make([]string, len(c.Labels))
	for i, l := range c.Labels {
		out[i] = l.Name
	}
	return out
}

// Version fingerprints everything that affects classification. Results stored
// with a different version are considered stale and get reclassified.
func (c *Config) Version() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00%s\x00", promptVersion, c.Claude.Model, c.Claude.Effort, c.Claude.MaxBodyChars, c.Claude.Instructions)
	for _, l := range c.Labels {
		fmt.Fprintf(h, "%s\x00%s\x00", l.Name, l.Description)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}
