package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// opItem is the part of `op item get --format json` the tool uses. Raw
// keeps the whole document so migrate can edit it without losing fields.
type opItem struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Fields []opField `json:"fields"`
	Raw    map[string]any
}

type opField struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// errNotFound: the vault has no item by that name.
var errNotFound = errors.New("item not found")

// unreachableError: 1Password couldn't be reached (network, timeout,
// server error), as opposed to a configuration problem.
type unreachableError struct{ msg string }

func (e *unreachableError) Error() string { return e.msg }

// opClient runs the op CLI. Messages from op go through redact before they
// reach an error, so the service account token never appears in output.
type opClient struct {
	vault   string
	timeout time.Duration
	env     []string
	calls   int
}

func newOpClient(vault string, timeout time.Duration) (*opClient, func(), error) {
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") == "" {
		return nil, nil, errors.New("OP_SERVICE_ACCOUNT_TOKEN is not set")
	}
	if vault == "" {
		return nil, nil, errors.New("no vault: set OP_VAULT or pass --vault")
	}
	if _, err := exec.LookPath("op"); err != nil {
		return nil, nil, errors.New("the op CLI is not on PATH")
	}
	env := os.Environ()
	cleanup := func() {}
	// op wants a private config directory. The container may run as any
	// uid (to own the files it writes), whose home may not be writable.
	if os.Getenv("OP_CONFIG_DIR") == "" {
		dir, err := os.MkdirTemp("", "op-config-")
		if err != nil {
			return nil, nil, fmt.Errorf("creating op config dir: %w", err)
		}
		env = append(env, "OP_CONFIG_DIR="+dir)
		cleanup = func() { os.RemoveAll(dir) }
	}
	return &opClient{vault: vault, timeout: timeout, env: env}, cleanup, nil
}

func (c *opClient) run(stdin []byte, args ...string) ([]byte, error) {
	c.calls++
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "op", args...)
	cmd.Env = c.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, &unreachableError{fmt.Sprintf("op %s timed out after %s", args[0]+" "+args[1], c.timeout)}
	}
	msg := opMessage(stderr.String())
	if msg == "" {
		msg = err.Error()
	}
	return nil, classify(msg)
}

// getItem fetches an item with all its field values.
func (c *opClient) getItem(name string) (*opItem, error) {
	out, err := c.run(nil, "item", "get", name, "--vault", c.vault, "--format", "json", "--reveal")
	if err != nil {
		return nil, err
	}
	var item opItem
	if err := json.Unmarshal(out, &item); err != nil {
		return nil, fmt.Errorf("op item get %q: unexpected output", name)
	}
	if err := json.Unmarshal(out, &item.Raw); err != nil {
		return nil, fmt.Errorf("op item get %q: unexpected output", name)
	}
	return &item, nil
}

// createItem creates an item from a JSON template on stdin (values never
// go on the command line).
func (c *opClient) createItem(tmpl map[string]any) error {
	data, err := json.Marshal(tmpl)
	if err != nil {
		return err
	}
	_, err = c.run(data, "item", "create", "--vault", c.vault, "--format", "json", "-")
	return err
}

// editItem replaces an item's fields from a JSON template on stdin.
func (c *opClient) editItem(id string, tmpl map[string]any) error {
	data, err := json.Marshal(tmpl)
	if err != nil {
		return err
	}
	_, err = c.run(data, "item", "edit", id, "--vault", c.vault, "--format", "json")
	return err
}

// field returns the value of the field labelled name, whether it exists,
// and an error if several fields share the label.
func (it *opItem) field(name string) (string, bool, error) {
	var value string
	n := 0
	for _, f := range it.Fields {
		if f.Label == name {
			value = f.Value
			n++
		}
	}
	if n > 1 {
		return "", false, fmt.Errorf("item %q has %d fields named %s; keep one", it.Title, n, name)
	}
	return value, n == 1, nil
}

// opMessage trims op's stderr to its message: the first non-empty line,
// without the "[ERROR] 2024/01/02 15:04:05 " prefix, token redacted.
func opMessage(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[ERROR] ") {
			parts := strings.SplitN(line, " ", 4)
			if len(parts) == 4 {
				line = parts[3]
			}
		}
		return redact(line)
	}
	return ""
}

// redact removes the service account token from a message.
func redact(s string) string {
	if tok := os.Getenv("OP_SERVICE_ACCOUNT_TOKEN"); len(tok) >= 8 {
		s = strings.ReplaceAll(s, tok, "<OP_SERVICE_ACCOUNT_TOKEN>")
	}
	return s
}

// classify turns an op error message into errNotFound, an
// unreachableError (network, timeouts, server errors: the last good file
// is kept), or a fatal error (configuration: wrong vault, bad token,
// ambiguous item). A message that matches nothing counts as unreachable.
func classify(msg string) error {
	lower := strings.ToLower(msg)
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(lower, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("isn't an item"):
		return errNotFound
	case has("dial tcp", "no such host", "connection refused", "connection reset", "timeout",
		"timed out", "deadline exceeded", "network is unreachable", "temporary failure", "tls handshake",
		"eof", "500", "502", "503", "504", "429", "too many requests", "service unavailable",
		"bad gateway", "internal server error"):
		return &unreachableError{"op: " + msg}
	case has("isn't a vault", "more than one", "unauthorized", "forbidden", "401", "403",
		"authenticat", "invalid token", "token is invalid", "signed in", "sign in", "permission",
		"unknown flag", "unknown command", "unknown shorthand"):
		return errors.New("op: " + msg)
	}
	return &unreachableError{"op: " + msg}
}
