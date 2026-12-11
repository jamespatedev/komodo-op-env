package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary doubles as a fake `op`: tests put a script named op on
// PATH that re-runs this binary with FAKE_OP=1. Its vault lives in a JSON
// file (FAKE_OP_STATE: vault name -> item title -> item), and it logs each
// call to FAKE_OP_LOG. FAKE_OP_FAIL makes every call fail with that
// message on stderr.

func TestMain(m *testing.M) {
	if os.Getenv("FAKE_OP") == "1" {
		os.Exit(fakeOp(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type fakeState map[string]map[string]map[string]any

func fakeOp(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(msg string) int {
		fmt.Fprintf(stderr, "[ERROR] 2026/12/11 10:00:00 %s\n", msg)
		return 1
	}
	if f, err := os.OpenFile(os.Getenv("FAKE_OP_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") == "" {
		return fail("You are not currently signed in.")
	}
	if fi, err := os.Stat(os.Getenv("OP_CONFIG_DIR")); err != nil || !fi.IsDir() {
		return fail("config dir missing")
	}
	if msg := os.Getenv("FAKE_OP_FAIL"); msg != "" {
		return fail(strings.ReplaceAll(msg, "$TOKEN", os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")))
	}
	path := os.Getenv("FAKE_OP_STATE")
	var state fakeState
	data, err := os.ReadFile(path)
	if err != nil {
		return fail("fake: no state")
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return fail("fake: bad state")
	}
	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--vault" || a == "--format":
			flags[a] = args[i+1]
			i++
		case strings.HasPrefix(a, "--"):
			flags[a] = "true"
		default:
			pos = append(pos, a)
		}
	}
	vault, ok := state[flags["--vault"]]
	if !ok {
		return fail(fmt.Sprintf("%q isn't a vault in this account. Specify the vault with its UUID or name.", flags["--vault"]))
	}
	if len(pos) < 2 || pos[0] != "item" {
		return fail("unknown command")
	}
	save := func() int {
		out, _ := json.Marshal(state)
		if err := os.WriteFile(path, out, 0o600); err != nil {
			return fail("fake: save")
		}
		return 0
	}
	readItem := func() (map[string]any, bool) {
		var item map[string]any
		in, _ := io.ReadAll(stdin)
		return item, json.Unmarshal(in, &item) == nil
	}
	switch pos[1] {
	case "get":
		if flags["--format"] != "json" || flags["--reveal"] != "true" {
			return fail("fake: want --format json --reveal")
		}
		item, ok := vault[pos[2]]
		if !ok {
			return fail(fmt.Sprintf("%q isn't an item in the %q vault. Specify the item with its UUID, name, or domain.", pos[2], flags["--vault"]))
		}
		json.NewEncoder(stdout).Encode(item)
		return 0
	case "create":
		if len(pos) != 3 || pos[2] != "-" {
			return fail("fake: create wants -")
		}
		item, ok := readItem()
		if !ok {
			return fail("fake: bad template")
		}
		title, _ := item["title"].(string)
		item["id"] = "id-" + title
		vault[title] = item
		return save()
	case "edit":
		item, ok := readItem()
		if !ok {
			return fail("fake: bad template")
		}
		for title, it := range vault {
			if it["id"] == pos[2] {
				vault[title] = item
				return save()
			}
		}
		return fail(fmt.Sprintf("%q isn't an item in the %q vault.", pos[2], flags["--vault"]))
	}
	return fail("unknown command")
}

// fakeItem builds an item in op's JSON shape from label/value pairs.
func fakeItem(title string, kv ...string) map[string]any {
	fields := []any{map[string]any{"id": "notesPlain", "type": "STRING", "purpose": "NOTES", "label": "notesPlain"}}
	for i := 0; i+1 < len(kv); i += 2 {
		fields = append(fields, map[string]any{
			"id": fmt.Sprintf("f%d", i), "type": "CONCEALED", "label": kv[i], "value": kv[i+1],
			"section": map[string]any{"id": "add more"},
		})
	}
	return map[string]any{"id": "id-" + title, "title": title, "category": "SECURE_NOTE", "fields": fields}
}

// env is one test's world: a stack directory, a fake vault, and op on PATH.
type env struct {
	t     *testing.T
	dir   string
	state string
	log   string
}

func newEnv(t *testing.T, items ...map[string]any) *env {
	t.Helper()
	base := t.TempDir()
	e := &env{t: t, dir: filepath.Join(base, "stack"), state: filepath.Join(base, "state.json"), log: filepath.Join(base, "op.log")}
	if err := os.Mkdir(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	vault := map[string]map[string]any{}
	for _, it := range items {
		vault[it["title"].(string)] = it
	}
	e.saveState(fakeState{"Homelab": vault})

	bin := filepath.Join(base, "bin")
	os.Mkdir(bin, 0o755)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nFAKE_OP=1 exec %q \"$@\"\n", exe)
	if err := os.WriteFile(filepath.Join(bin, "op"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_OP_STATE", e.state)
	t.Setenv("FAKE_OP_LOG", e.log)
	t.Setenv("FAKE_OP_FAIL", "")
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops_FAKE-TEST-TOKEN-0123456789")
	t.Setenv("OP_VAULT", "Homelab")
	t.Setenv("OP_CONFIG_DIR", "")
	return e
}

func (e *env) saveState(s fakeState) {
	data, _ := json.Marshal(s)
	if err := os.WriteFile(e.state, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) loadState() fakeState {
	var s fakeState
	data, err := os.ReadFile(e.state)
	if err != nil {
		e.t.Fatal(err)
	}
	json.Unmarshal(data, &s)
	return s
}

func (e *env) write(name, content string) {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(name string) string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, name))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

// run runs the tool in the stack directory.
func (e *env) run(args ...string) (code int, stdout, stderr string) {
	e.t.Helper()
	var out, errb strings.Builder
	code = run(append(args, "--dir", e.dir), &out, &errb)
	return code, out.String(), errb.String()
}

// opCalls returns the op invocations so far.
func (e *env) opCalls() []string {
	data, _ := os.ReadFile(e.log)
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
