package logquery

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/rootlyhq/rootly-tui/internal/config"
)

const savedFile = "log-queries.yaml"

var savedName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Saved returns the user's saved queries by name.
func Saved() (map[string]string, error) {
	queries := map[string]string{}
	data, err := os.ReadFile(savedPath())
	if errors.Is(err, fs.ErrNotExist) {
		return queries, nil
	}
	if err == nil {
		err = yaml.Unmarshal(data, &queries)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read saved queries: %w", err)
	}
	return queries, nil
}

// Save stores a query that Expand replaces @name with.
func Save(name, query string) error {
	if !savedName.MatchString(name) {
		return fmt.Errorf("invalid name %q: use letters, digits, dots, dashes and underscores", name)
	}
	queries, err := Saved()
	if err != nil {
		return err
	}
	// Expanding now keeps saved queries free of references to each other.
	if query, err = Expand(query); err != nil {
		return err
	}
	if query == "" {
		return fmt.Errorf("the query is empty")
	}
	queries[name] = query
	data, err := yaml.Marshal(queries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(savedPath(), data, 0o600)
}

// Expand replaces every @name in a query with the saved query of that name.
// Attribute filters such as @http.status_code:502 stay as they are.
func Expand(query string) (string, error) {
	clauses := Split(query)
	var queries map[string]string
	for i, clause := range clauses {
		name, isReference := strings.CutPrefix(clause, "@")
		if !isReference || !savedName.MatchString(name) {
			continue
		}
		if queries == nil {
			var err error
			if queries, err = Saved(); err != nil {
				return "", err
			}
		}
		saved, ok := queries[name]
		if !ok {
			return "", fmt.Errorf("no saved query named %q", name)
		}
		clauses[i] = saved
	}
	return strings.Join(clauses, " "), nil
}

func savedPath() string {
	return filepath.Join(config.Dir(), savedFile)
}
