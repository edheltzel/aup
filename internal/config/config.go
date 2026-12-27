package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Step struct {
	Label       string
	Color       string
	Binary      string
	Installed   string
	Version     string
	Args        []string
	Interactive bool
	Env         map[string]string
	Timeout     time.Duration
	SkipSummary *regexp.Regexp
}

type Config struct {
	Steps      []Step
	AutoClose  bool
	CloseAfter time.Duration
}

const DefaultCloseAfter = 10 * time.Second

type RowError struct {
	Table string
	Row   int
	Msg   string
	Label string
}

func (e RowError) Error() string { return fmt.Sprintf("%s %d: %s", e.Table, e.Row, e.Msg) }

var tables = []string{"step", "harness"}

// GAP exits 1 for both skipped installations and failed updates.
var gapSkips = regexp.MustCompile(`(?m)^\d+ updated, \d+ adopted, \d+ current, [1-9]\d* skipped, 0 failed\r?\n\z`)

func Path(flag, home string) string {
	if flag != "" {
		return flag
	}
	if p := os.Getenv("AUP_CONFIG"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".config")
	}
	current := filepath.Join(dir, "aup", "config.toml")
	if _, err := os.Stat(current); err == nil {
		return current
	}
	legacy := filepath.Join(dir, "aup", "harnesses.toml")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return current
}

func Load(path string) (cfg Config, bad []RowError, err error) {
	var doc map[string]any
	if _, err := toml.DecodeFile(path, &doc); err != nil {
		return cfg, nil, err
	}
	cfg.CloseAfter = DefaultCloseAfter
	switch v := doc["auto_close"].(type) {
	case nil:
	case bool:
		cfg.AutoClose = v
	default:
		return cfg, nil, errors.New("auto_close must be true or false")
	}
	if v, ok := doc["close_after"]; ok {
		d, err := time.ParseDuration(field(v))
		if err != nil || d < 0 {
			return cfg, nil, errors.New("close_after must be a duration like \"10s\", or \"0s\" to wait for Enter")
		}
		cfg.CloseAfter = d
	}
	for _, table := range tables {
		rows, ok := doc[table].([]map[string]any)
		if !ok && doc[table] != nil {
			return cfg, nil, errors.New(table + " must be an array of tables")
		}
		for i, row := range rows {
			s, msg := parse(row)
			if msg != "" {
				bad = append(bad, RowError{Table: table, Row: i + 1, Msg: msg, Label: s.Label})
				continue
			}
			cfg.Steps = append(cfg.Steps, s)
		}
	}
	return cfg, bad, nil
}

func parse(row map[string]any) (Step, string) {
	s := Step{
		Label:     field(row["label"]),
		Color:     field(row["color"]),
		Binary:    field(row["binary"]),
		Installed: field(row["installed"]),
		Version:   field(row["version"]),
	}
	if provider, ok := row["skills_provider"]; ok {
		for _, key := range []string{"binary", "args", "installed", "version"} {
			if _, set := row[key]; set {
				return s, "skills_provider cannot be combined with " + key
			}
		}
		switch provider {
		case "gap":
			s.Binary = "gap"
			s.Args = []string{"update", "--global"}
			s.SkipSummary = gapSkips
		case "skills.sh":
			s.Binary = "npx"
			s.Args = []string{"skills", "update", "--global"}
		default:
			return s, `skills_provider must be "gap" or "skills.sh"`
		}
	}
	var missing []string
	for _, c := range [][2]string{{"label", s.Label}, {"color", s.Color}, {"binary", s.Binary}} {
		if c[1] == "" {
			missing = append(missing, c[0])
		}
	}
	if len(missing) > 0 {
		return s, "missing " + strings.Join(missing, ", ")
	}
	if s.Installed == "" {
		s.Installed = s.Binary
	}
	if s.Version == "" {
		s.Version = "-"
	}
	switch a := row["args"].(type) {
	case nil:
	case string:
		s.Args = strings.Fields(a)
	case []any:
		for _, x := range a {
			s.Args = append(s.Args, fmt.Sprint(x))
		}
	default:
		return s, "args must be a string or list"
	}
	switch v := row["interactive"].(type) {
	case nil:
	case bool:
		s.Interactive = v
	default:
		return s, "interactive must be true or false"
	}
	switch v := row["env"].(type) {
	case nil:
	case map[string]any:
		s.Env = map[string]string{}
		for k, x := range v {
			s.Env[k] = fmt.Sprint(x)
		}
	default:
		return s, "env must be a table"
	}
	if v, ok := row["timeout"]; ok {
		d, err := time.ParseDuration(field(v))
		if err != nil || d <= 0 {
			return s, "timeout must be a duration like \"10m\""
		}
		s.Timeout = d
	}
	return s, ""
}

func field(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
