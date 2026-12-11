package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Every secret value used in these tests contains this marker, so a test
// can check that output never shows a value.
const marker = "S3CRET"

func noValues(t *testing.T, outputs ...string) {
	t.Helper()
	for _, o := range outputs {
		if strings.Contains(o, marker) || strings.Contains(o, "FAKE-TEST-TOKEN") {
			t.Errorf("output shows a secret value:\n%s", o)
		}
	}
}

func parseEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	vals, err := readEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return vals
}

const basicCompose = `
services:
  app:
    image: example/app:${APP_TAG:-latest}
    environment:
      DB_PASSWORD: ${DB_PASSWORD}
      API_KEY: $API_KEY
      PRICE: "$$5"         # literal dollar, not a variable
      LOG_LEVEL: ${LOG_LEVEL:-info}
    # COMMENTED: ${NOT_A_VAR}
`

func TestLookupOrder(t *testing.T) {
	e := newEnv(t,
		fakeItem("mystack", "DB_PASSWORD", "db-"+marker, "UNUSED", "x-"+marker),
		fakeItem("shared", "DB_PASSWORD", "shared-db-"+marker, "API_KEY", "api-"+marker, "LOG_LEVEL", "debug-"+marker),
	)
	e.write("compose.yaml", basicCompose)
	code, out, errOut := e.run("mystack")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	want := map[string]string{
		"DB_PASSWORD": "db-" + marker,    // stack item wins
		"API_KEY":     "api-" + marker,   // from shared
		"LOG_LEVEL":   "debug-" + marker, // found, so written despite the default
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("env file = %v, want %v", got, want)
	}
	fi, _ := os.Stat(filepath.Join(e.dir, ".env.mystack"))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	calls := e.opCalls()
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "item get mystack ") || !strings.HasPrefix(calls[1], "item get shared ") {
		t.Errorf("op calls = %q, want one get of mystack then one of shared", calls)
	}
	if !strings.Contains(out, "1 from mystack") || !strings.Contains(out, "2 from shared") {
		t.Errorf("summary: %s", out)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(e.dir)
	for _, de := range entries {
		if strings.Contains(de.Name(), ".tmp-") {
			t.Errorf("leftover %s", de.Name())
		}
	}
}

func TestSharedNotFetchedWhenStackItemSuffices(t *testing.T) {
	e := newEnv(t, fakeItem("mystack", "DB_PASSWORD", "a"+marker, "API_KEY", "b"+marker))
	e.write("compose.yaml", basicCompose)
	if code, _, errOut := e.run("mystack"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if calls := e.opCalls(); len(calls) != 2 {
		// LOG_LEVEL and APP_TAG are still looked up in shared.
		t.Errorf("op calls = %q", calls)
	}
	e2 := newEnv(t, fakeItem("mystack", "A", "a"+marker))
	e2.write("compose.yaml", "services: {app: {image: x, environment: {A: $A}}}\n")
	if code, _, errOut := e2.run("mystack"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if calls := e2.opCalls(); len(calls) != 1 {
		t.Errorf("op calls = %q, want only the stack item", calls)
	}
}

func TestMissingVariable(t *testing.T) {
	e := newEnv(t, fakeItem("shared", "API_KEY", "api-"+marker))
	e.write("compose.yaml", basicCompose)
	code, out, errOut := e.run("mystack")
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	noValues(t, out, errOut)
	for _, s := range []string{"DB_PASSWORD not found", `"mystack" (no such item)`, `"shared"`, `vault "Homelab"`} {
		if !strings.Contains(errOut, s) {
			t.Errorf("error lacks %q:\n%s", s, errOut)
		}
	}
	if strings.Contains(errOut, "LOG_LEVEL") || strings.Contains(errOut, "APP_TAG") {
		t.Errorf("variables with defaults reported missing:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".env.mystack")); !os.IsNotExist(err) {
		t.Error("env file written despite a missing variable")
	}
}

func TestDefaultsAndStackEnvironment(t *testing.T) {
	e := newEnv(t, fakeItem("shared", "FOUND", "f"+marker))
	e.write("compose.yaml", `
services:
  app:
    image: x
    environment:
      A: ${OPT_DASH-x}
      B: ${OPT_COLON:-}
      C: ${OPT_ALT:+yes}
      D: ${OUTER:-${INNER}}
      E: ${FROM_ENV}
      F: ${FOUND}
      G: ${REQ:?must be set}
`)
	// FROM_ENV is set in the stack's own .env (Komodo's environment).
	e.write(".env", "FROM_ENV=plain-value\n")
	code, out, errOut := e.run("check", "mystack")
	noValues(t, out, errOut)
	if code != 1 || !strings.Contains(errOut, "REQ not found") {
		t.Fatalf("exit %d, want 1 for REQ:\n%s%s", code, out, errOut)
	}
	for _, name := range []string{"OPT_DASH", "OPT_COLON", "OPT_ALT", "OUTER", "INNER", "FROM_ENV"} {
		if strings.Contains(errOut, name) {
			t.Errorf("%s reported missing:\n%s", name, errOut)
		}
	}
	if !regexpLine(out, "FROM_ENV", "environment") || !regexpLine(out, "INNER", "default") || !regexpLine(out, "FOUND", "item shared") {
		t.Errorf("check output:\n%s", out)
	}
	e.write(".env", "FROM_ENV=plain-value\nREQ=set\n")
	code, out, errOut = e.run("mystack")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	if want := map[string]string{"FOUND": "f" + marker}; !reflect.DeepEqual(got, want) {
		t.Errorf("env file = %v, want %v", got, want)
	}
}

func regexpLine(out, name, from string) bool {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == name && strings.HasSuffix(line, from) {
			return true
		}
	}
	return false
}

func TestOutageKeepsLastFile(t *testing.T) {
	e := newEnv(t, fakeItem("mystack", "DB_PASSWORD", "db"+marker, "API_KEY", "k"+marker))
	e.write("compose.yaml", basicCompose)
	if code, _, errOut := e.run("mystack"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	before := e.read(".env.mystack")

	t.Setenv("FAKE_OP_FAIL", `Get "https://my.1password.com/api/v2/vault": dial tcp: lookup my.1password.com: no such host`)
	code, out, errOut := e.run("mystack")
	if code != 0 {
		t.Fatalf("exit %d during outage: %s", code, errOut)
	}
	noValues(t, out, errOut)
	if !strings.Contains(errOut, "warning: 1Password unreachable") || !strings.Contains(errOut, "no such host") {
		t.Errorf("no outage warning:\n%s", errOut)
	}
	if e.read(".env.mystack") != before {
		t.Error("env file changed during outage")
	}

	// A new required variable the last file lacks still fails.
	e.write("compose.yaml", basicCompose+"      NEW_ONE: ${NEW_ONE}\n")
	code, _, errOut = e.run("mystack")
	if code != 1 || !strings.Contains(errOut, "lacks: NEW_ONE") {
		t.Errorf("exit %d, want failure naming NEW_ONE:\n%s", code, errOut)
	}

	// No previous file: fail.
	os.Remove(filepath.Join(e.dir, ".env.mystack"))
	if code, _, errOut = e.run("mystack"); code != 1 || !strings.Contains(errOut, "no previous .env.mystack") {
		t.Errorf("exit %d without a previous file:\n%s", code, errOut)
	}
}

func TestConfigErrorsAreFatal(t *testing.T) {
	e := newEnv(t, fakeItem("mystack", "DB_PASSWORD", "d"+marker, "API_KEY", "k"+marker))
	e.write("compose.yaml", basicCompose)
	if code, _, errOut := e.run("mystack"); code != 0 {
		t.Fatal(errOut)
	}
	code, out, errOut := e.run("mystack", "--vault", "Nope")
	if code != 1 || !strings.Contains(errOut, `"Nope" isn't a vault`) {
		t.Errorf("wrong vault: exit %d:\n%s", code, errOut)
	}
	noValues(t, out, errOut)

	// op echoing the token never shows it.
	t.Setenv("FAKE_OP_FAIL", "authentication failed for token $TOKEN")
	code, out, errOut = e.run("mystack")
	if code != 1 || !strings.Contains(errOut, "<OP_SERVICE_ACCOUNT_TOKEN>") {
		t.Errorf("bad token: exit %d:\n%s", code, errOut)
	}
	noValues(t, out, errOut)

	t.Setenv("FAKE_OP_FAIL", "")
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
	if code, _, errOut = e.run("mystack"); code != 1 || !strings.Contains(errOut, "OP_SERVICE_ACCOUNT_TOKEN is not set") {
		t.Errorf("no token: exit %d:\n%s", code, errOut)
	}
}

func TestDuplicateFieldIsAnError(t *testing.T) {
	e := newEnv(t, fakeItem("mystack", "A", "1"+marker, "A", "2"+marker))
	e.write("compose.yaml", "services: {app: {image: x, environment: {A: $A}}}\n")
	code, out, errOut := e.run("mystack")
	if code != 1 || !strings.Contains(errOut, `item "mystack" has 2 fields named A`) {
		t.Errorf("exit %d:\n%s", code, errOut)
	}
	noValues(t, out, errOut)
}

func TestSecretFiles(t *testing.T) {
	e := newEnv(t,
		fakeItem("mystack", "DB_PASSWORD", "line1\nline2 "+marker+"\n"),
		fakeItem("shared", "TLS_KEY", "key-"+marker, "SECRET_ENV", "env-"+marker),
	)
	e.write("compose.yaml", `
services:
  db:
    image: postgres
    environment:
      POSTGRES_PASSWORD_FILE: /run/secrets/db_password
    secrets: [db_password, tls_key, other, from_env]
secrets:
  db_password:
    file: ./secrets/mystack/DB_PASSWORD
  tls_key:
    file: secrets/mystack/TLS_KEY
  other:
    file: ./elsewhere/OTHER
  from_env:
    environment: SECRET_ENV
`)
	code, out, errOut := e.run("mystack")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	if got := e.read("secrets/mystack/DB_PASSWORD"); got != "line1\nline2 "+marker+"\n" {
		t.Errorf("DB_PASSWORD file = %q", got)
	}
	if got := e.read("secrets/mystack/TLS_KEY"); got != "key-"+marker {
		t.Errorf("TLS_KEY file = %q", got)
	}
	fi, _ := os.Stat(filepath.Join(e.dir, "secrets/mystack"))
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("secret dir mode %v", fi.Mode().Perm())
	}
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	if want := map[string]string{"SECRET_ENV": "env-" + marker}; !reflect.DeepEqual(got, want) {
		t.Errorf("env file = %v, want %v (secret files stay out of it)", got, want)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "elsewhere")); !os.IsNotExist(err) {
		t.Error("wrote a secret outside secrets/<stack>/")
	}

	// A secret file whose field is missing fails, naming the file.
	e.write("compose.yaml", "secrets:\n  x:\n    file: ./secrets/mystack/NOPE\n")
	code, _, errOut = e.run("mystack")
	if code != 1 || !strings.Contains(errOut, "NOPE (secret file secrets/mystack/NOPE) not found") {
		t.Errorf("exit %d:\n%s", code, errOut)
	}
}

func TestAwkwardValuesRoundTrip(t *testing.T) {
	values := awkwardValues()
	kv := []string{}
	var compose strings.Builder
	compose.WriteString("services:\n  app:\n    image: x\n    environment:\n")
	for i, v := range values {
		name := "V" + string(rune('A'+i/26)) + string(rune('A'+i%26))
		kv = append(kv, name, v)
		compose.WriteString("      " + name + ": ${" + name + "}\n")
	}
	e := newEnv(t, fakeItem("mystack", kv...))
	e.write("compose.yaml", compose.String())
	code, out, errOut := e.run("mystack")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	for i := 0; i+1 < len(kv); i += 2 {
		if got[kv[i]] != kv[i+1] {
			t.Errorf("%s: compose reads %q, want %q", kv[i], got[kv[i]], kv[i+1])
		}
	}
}

func TestCheckShowsNoValues(t *testing.T) {
	e := newEnv(t,
		fakeItem("mystack", "DB_PASSWORD", "d"+marker),
		fakeItem("shared", "API_KEY", "k"+marker),
	)
	e.write("compose.yaml", basicCompose+"secrets:\n  s:\n    file: ./secrets/mystack/DB_PASSWORD\n")
	code, out, errOut := e.run("check", "mystack")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	noValues(t, out, errOut)
	for _, want := range [][2]string{
		{"DB_PASSWORD", "item mystack"}, {"API_KEY", "item shared"}, {"LOG_LEVEL", "default"}, {"APP_TAG", "default"},
	} {
		if !regexpLine(out, want[0], want[1]) {
			t.Errorf("check output lacks %s from %s:\n%s", want[0], want[1], out)
		}
	}
	if !strings.Contains(out, ".env.mystack, secrets/mystack/DB_PASSWORD") {
		t.Errorf("check output lacks uses:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".env.mystack")); !os.IsNotExist(err) {
		t.Error("check wrote a file")
	}
}

func TestComposeFileFlags(t *testing.T) {
	e := newEnv(t, fakeItem("mystack", "A", "a"+marker, "B", "b"+marker))
	e.write("docker-compose.yml", "services: {app: {image: x, environment: {A: $A}}}\n")
	e.write("override.yml", "services: {app: {environment: {B: $B}}}\n")
	code, _, errOut := e.run("mystack")
	if code != 1 || !strings.Contains(errOut, "compose.yaml") {
		t.Errorf("missing default compose.yaml: exit %d: %s", code, errOut)
	}
	code, _, errOut = e.run("-f", "docker-compose.yml", "mystack", "--file", "override.yml")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	if len(got) != 2 {
		t.Errorf("env file = %v", got)
	}
}

func TestMigrate(t *testing.T) {
	e := newEnv(t, fakeItem("shared", "X", "x"))
	envFile := filepath.Join(t.TempDir(), "old.env")
	os.WriteFile(envFile, []byte("# old\nDB_PASSWORD='db-"+marker+"'\nAPI_KEY=\"k-$$-"+marker+"\"\nUNUSED=u-"+marker+"\n"), 0o600)

	// Dry run writes nothing.
	code, out, errOut := e.run("migrate", "mystack", envFile, "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	if _, ok := e.loadState()["Homelab"]["mystack"]; ok {
		t.Fatal("dry run created the item")
	}

	// --used: only what the compose files reference.
	e.write("compose.yaml", basicCompose)
	code, out, errOut = e.run("migrate", "--used", "mystack", envFile)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	if !strings.Contains(out, "add      API_KEY") || strings.Contains(out, "UNUSED") {
		t.Errorf("migrate output:\n%s", out)
	}
	item := e.loadState()["Homelab"]["mystack"]
	if item == nil {
		t.Fatal("item not created")
	}

	// The tool now reads back what migrate wrote.
	if code, _, errOut := e.run("mystack"); code != 0 {
		t.Fatalf("sync after migrate: %s", errOut)
	}
	got := parseEnv(t, filepath.Join(e.dir, ".env.mystack"))
	if got["DB_PASSWORD"] != "db-"+marker || got["API_KEY"] != "k-$-"+marker {
		t.Errorf("after migrate, env file = %v", got)
	}

	// A second run: same values are left alone, a differing one is kept
	// unless --overwrite, new ones are added.
	os.WriteFile(envFile, []byte("DB_PASSWORD=changed-"+marker+"\nAPI_KEY=\"k-$$-"+marker+"\"\nNEW=n-"+marker+"\n"), 0o600)
	code, out, errOut = e.run("migrate", "mystack", envFile)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	noValues(t, out, errOut)
	for _, s := range []string{"same     API_KEY", "keep (1Password value differs; --overwrite replaces it) DB_PASSWORD", "add      NEW"} {
		if !strings.Contains(out, s) {
			t.Errorf("migrate output lacks %q:\n%s", s, out)
		}
	}
	code, out, errOut = e.run("migrate", "mystack", envFile, "--overwrite")
	if code != 0 || !strings.Contains(out, "replace  DB_PASSWORD") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	noValues(t, out, errOut)
	if code, _, errOut := e.run("mystack"); code != 0 {
		t.Fatal(errOut)
	}
	if got := parseEnv(t, filepath.Join(e.dir, ".env.mystack")); got["DB_PASSWORD"] != "changed-"+marker {
		t.Errorf("after --overwrite, DB_PASSWORD = %q", got["DB_PASSWORD"])
	}
	// Edits keep the item's other fields.
	fields := e.loadState()["Homelab"]["mystack"]["fields"].([]any)
	if fields[0].(map[string]any)["label"] != "notesPlain" {
		t.Errorf("notes field lost: %v", fields[0])
	}
	// Values went to op on stdin, never as arguments.
	for _, c := range e.opCalls() {
		if strings.Contains(c, marker) {
			t.Errorf("op called with a value in its arguments: %s", c)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"a", "b"}, {"../x"}, {"check"}, {"migrate", "x"}, {"--nope", "x"}} {
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
