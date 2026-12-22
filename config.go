package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/stats"
)

// defaultConfigFiles are read from the working directory when --config is not
// given.
var defaultConfigFiles = []string{".stablgo.yml", ".stablgo.yaml"}

// fileConfig is the content of .stablgo.yml. Flags given on the command line
// win over the file.
type fileConfig struct {
	path   string
	values map[string]string   // scalar settings by key
	lists  map[string][]string // only, skip
	ignore []scanner.Suppression
	own    []rules.Own
	tables map[string]stats.Size // sizes written by hand
}

var (
	configScalars = map[string]bool{"migrations": true, "pg-version": true, "base": true, "fail-on": true, "min-severity": true, "min-coverage": true, "lang": true, "require-ignore-reason": true, "compat-ignore-comments": true, "stats-file": true}
	configLists   = map[string]bool{"only": true, "skip": true, "enable": true, "require-settings": true}
	// the fields of an entry, for the settings that are lists of entries
	entryKeys = map[string][]string{"ignore": {"rule", "url", "reason", "until"}, "own-rules": {"id", "match", "message", "severity"}}
)

// loadConfig reads the config file. explicit is the --config value; without
// it, a missing default file is not an error.
func loadConfig(explicit string) (*fileConfig, error) {
	paths := defaultConfigFiles
	if explicit != "" {
		paths = []string{explicit}
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && explicit == "" {
				continue
			}
			return nil, fmt.Errorf("config: %w", err)
		}
		cfg, err := parseConfig(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		cfg.path = p
		return cfg, nil
	}
	return nil, nil
}

// parseConfig reads the small YAML subset stablgo's config uses: top-level
// `key: value` pairs, lists of scalars (`[a, b]` or `- a` lines) and the
// `ignore:` list of mappings. Anything else is an error with a line number,
// so a typo never silently disables a setting.
func parseConfig(data []byte) (*fileConfig, error) {
	cfg := &fileConfig{values: map[string]string{}, lists: map[string][]string{}}
	block := ""     // the top-level key whose block we are in
	itemIndent := 0 // indentation of the keys of the current ignore item
	var item map[string]string
	var itemLine int

	flush := func() error {
		if item == nil {
			return nil
		}
		if err := cfg.addEntry(block, item); err != nil {
			return fmt.Errorf("line %d: %w", itemLine, err)
		}
		item = nil
		return nil
	}

	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for i, raw := range lines {
		n := i + 1
		line := strings.TrimRight(stripComment(raw), " \t")
		if strings.TrimSpace(line) == "" || strings.TrimSpace(line) == "---" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if strings.HasPrefix(strings.TrimLeft(line, " "), "\t") {
			return nil, fmt.Errorf("line %d: use spaces, not tabs, for indentation", n)
		}
		text := strings.TrimSpace(line)

		if indent == 0 {
			if err := flush(); err != nil {
				return nil, err
			}
			key, value, ok := splitKey(text)
			if !ok {
				return nil, fmt.Errorf("line %d: expected `key: value`", n)
			}
			switch {
			case configScalars[key]:
				if value == "" {
					return nil, fmt.Errorf("line %d: %s needs a value", n, key)
				}
				cfg.values[key] = unquote(value)
				block = ""
			case configLists[key]:
				cfg.lists[key] = nil
				if value != "" {
					list, err := inlineList(value)
					if err != nil {
						return nil, fmt.Errorf("line %d: %w", n, err)
					}
					cfg.lists[key] = list
					block = ""
				} else {
					block = key
				}
			case key == "tables":
				if value != "" {
					return nil, fmt.Errorf("line %d: tables takes one `table: size` per line below it", n)
				}
				block, cfg.tables = key, map[string]stats.Size{}
			case entryKeys[key] != nil:
				if value != "" && value != "[]" {
					return nil, fmt.Errorf("line %d: %s takes a list of entries (- %s: …)", n, key, entryKeys[key][0])
				}
				block = key
			default:
				return nil, fmt.Errorf("line %d: unknown setting %q", n, key)
			}
			continue
		}

		switch {
		case configLists[block]:
			if !strings.HasPrefix(text, "- ") && text != "-" {
				return nil, fmt.Errorf("line %d: expected a list item (- value) under %s", n, block)
			}
			cfg.lists[block] = append(cfg.lists[block], unquote(strings.TrimSpace(strings.TrimPrefix(text, "-"))))
		case block == "tables":
			name, value, ok := splitKey(text)
			if !ok {
				return nil, fmt.Errorf("line %d: expected `table: size`", n)
			}
			size, err := stats.ParseSize(unquote(value))
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			cfg.tables[name] = size
		case entryKeys[block] != nil:
			if strings.HasPrefix(text, "- ") || text == "-" {
				if err := flush(); err != nil {
					return nil, err
				}
				item, itemLine = map[string]string{}, n
				rest := strings.TrimSpace(strings.TrimPrefix(text, "-"))
				// Following keys line up with the first key: "- rule: x" at
				// indent 2 puts "reason:" at indent 4.
				itemIndent = indent + len(text) - len(strings.TrimLeft(text[1:], " "))
				if rest == "" {
					itemIndent = -1 // keys follow on the next lines
					continue
				}
				if err := setItemKey(item, block, rest, n); err != nil {
					return nil, err
				}
				continue
			}
			if item == nil {
				return nil, fmt.Errorf("line %d: expected an entry of %s starting with -", n, block)
			}
			if itemIndent == -1 {
				itemIndent = indent
			}
			if indent != itemIndent {
				return nil, fmt.Errorf("line %d: inconsistent indentation in an entry of %s", n, block)
			}
			if err := setItemKey(item, block, text, n); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("line %d: unexpected indentation", n)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func setItemKey(item map[string]string, block, text string, n int) error {
	key, value, ok := splitKey(text)
	if !ok {
		return fmt.Errorf("line %d: expected `key: value`", n)
	}
	if !slices.Contains(entryKeys[block], key) {
		return fmt.Errorf("line %d: unknown %s field %q (use %s)", n, block, key, strings.Join(entryKeys[block], ", "))
	}
	item[key] = unquote(value)
	return nil
}

func (cfg *fileConfig) addEntry(block string, item map[string]string) error {
	if block == "own-rules" {
		r, err := ownRule(item)
		if err == nil && slices.ContainsFunc(cfg.own, func(o rules.Own) bool { return o.ID == r.ID }) {
			err = fmt.Errorf("the rule %s is there twice", r.ID)
		}
		cfg.own = append(cfg.own, r)
		return err
	}
	s, err := suppressionFrom(item)
	cfg.ignore = append(cfg.ignore, s)
	return err
}

var ownID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func ownRule(item map[string]string) (rules.Own, error) {
	id := strings.TrimPrefix(item["id"], rules.OwnPrefix)
	if !ownID.MatchString(id) {
		return rules.Own{}, fmt.Errorf("a rule needs an id of small letters, digits and hyphens, got %q", item["id"])
	}
	if item["match"] == "" || item["message"] == "" {
		return rules.Own{}, fmt.Errorf("the rule %s needs match (a regular expression) and message", id)
	}
	match, err := regexp.Compile("(?i)" + item["match"])
	if err != nil {
		return rules.Own{}, fmt.Errorf("the rule %s: %w", id, err)
	}
	if match.MatchString("") {
		return rules.Own{}, fmt.Errorf("the rule %s matches everything", id)
	}
	severity := scanner.SeverityMedium
	if v := item["severity"]; v != "" {
		if severity, err = scanner.ParseSeverity(v); err != nil {
			return rules.Own{}, fmt.Errorf("the rule %s: %w", id, err)
		}
	}
	return rules.Own{Match: match, Rule: scanner.Rule{ID: rules.OwnPrefix + id, Category: scanner.CategoryProcess, Title: item["message"], Severity: severity}}, nil
}

func suppressionFrom(item map[string]string) (scanner.Suppression, error) {
	s := scanner.Suppression{Rule: item["rule"], URL: item["url"], Reason: item["reason"]}
	if s.Rule == "" {
		return s, errors.New("an ignore entry needs a rule")
	}
	if strings.TrimSpace(s.Reason) == "" {
		return s, fmt.Errorf("ignore entry for %s needs a reason (why is this accepted?)", s.Rule)
	}
	if u := item["until"]; u != "" {
		d, err := time.Parse("2006-01-02", u)
		if err != nil {
			return s, fmt.Errorf("until must be a date like 2027-03-31, got %q", u)
		}
		s.Until = d.Add(24*time.Hour - time.Nanosecond) // valid through that day
	}
	return s, nil
}

func splitKey(text string) (key, value string, ok bool) {
	k, v, found := strings.Cut(text, ":")
	k = strings.TrimSpace(k)
	if !found || k == "" || strings.ContainsAny(k, " \"'") {
		return "", "", false
	}
	return k, strings.TrimSpace(v), true
}

// stripComment removes a # comment that is not inside quotes.
func stripComment(line string) string {
	var quote rune
	for i, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		}
	}
	return line
}

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func inlineList(v string) ([]string, error) {
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return []string{unquote(v)}, nil
	}
	var out []string
	for _, part := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(v, "["), "]"), ",") {
		if p := unquote(part); p != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

// applyConfig copies config values into the flags of the same name that the
// user did not set.
func applyConfig(fs *flag.FlagSet, cfg *fileConfig) error {
	if cfg == nil {
		return nil
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	apply := func(key, value string) error {
		if key == "migrations" || key == "require-settings" || set[key] {
			return nil // they have no flag, or the command line wins
		}
		if err := fs.Set(key, value); err != nil {
			return fmt.Errorf("%s: %s: %v", cfg.path, key, err)
		}
		return nil
	}
	for key, value := range cfg.values {
		if err := apply(key, value); err != nil {
			return err
		}
	}
	for key, list := range cfg.lists {
		if err := apply(key, strings.Join(list, ",")); err != nil {
			return err
		}
	}
	return nil
}
