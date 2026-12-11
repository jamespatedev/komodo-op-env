// Command komodo-op-env writes a Komodo stack's secrets from 1Password into
// an env file (and secret files) just before the stack deploys.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

var version = "dev"

const usage = `Usage:
  komodo-op-env [flags] <stack>                     fetch the stack's variables, write .env.<stack>
  komodo-op-env check [flags] <stack>               show where each variable comes from (no values)
  komodo-op-env migrate [flags] <stack> <env-file>  copy an env file's variables into item <stack>
  komodo-op-env version

Flags (any position):
  -f, --file PATH      compose file, relative to --dir; repeat for several (default compose.yaml)
  --env-file PATH      the stack's own env file: variables set there aren't fetched;
                       repeat for several (default .env, if it exists)
  --dir DIR            the stack's run directory (default: the working directory)
  --vault NAME         1Password vault (default $OP_VAULT)
  --out PATH           env file to write, relative to --dir (default .env.<stack>)
  --timeout DURATION   limit for each op call (default 60s)
migrate only:
  --used               only the variables the compose files use
  --overwrite          replace fields whose value differs (default: keep them)
  --dry-run            show what would change, write nothing

Environment: OP_SERVICE_ACCOUNT_TOKEN (required), OP_VAULT.
`

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

type options struct {
	dir       string
	files     stringList
	envFiles  stringList
	vault     string
	out       string
	timeout   time.Duration
	used      bool
	overwrite bool
	dryRun    bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// errUsage marks errors that should print the usage text.
var errUsage = errors.New("usage")

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "sync"
	if len(args) > 0 {
		switch args[0] {
		case "check", "migrate":
			cmd, args = args[0], args[1:]
		case "version", "--version", "-version":
			fmt.Fprintln(stdout, "komodo-op-env", version)
			return 0
		case "help", "-h", "--help", "-help":
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	o, pos, err := parseFlags(args)
	if err != nil {
		fmt.Fprintf(stderr, "komodo-op-env: %v\n\n%s", err, usage)
		return 2
	}
	want := 1
	if cmd == "migrate" {
		want = 2
	}
	if len(pos) != want {
		fmt.Fprintf(stderr, "komodo-op-env: %s takes %d argument(s), got %d\n\n%s", cmd, want, len(pos), usage)
		return 2
	}
	stack := pos[0]
	if err := checkStackName(stack); err != nil {
		fmt.Fprintf(stderr, "komodo-op-env: %v\n", err)
		return 2
	}
	if o.out == "" {
		o.out = ".env." + stack
	}
	switch cmd {
	case "check":
		err = runCheck(o, stack, stdout)
	case "migrate":
		err = runMigrate(o, stack, pos[1], stdout)
	default:
		err = runSync(o, stack, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "komodo-op-env: %s: %s\n", stack, redact(err.Error()))
		return 1
	}
	return 0
}

// parseFlags accepts flags before, between and after the positional
// arguments.
func parseFlags(args []string) (*options, []string, error) {
	o := &options{}
	fs := flag.NewFlagSet("komodo-op-env", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(&o.files, "f", "")
	fs.Var(&o.files, "file", "")
	fs.Var(&o.envFiles, "env-file", "")
	fs.StringVar(&o.dir, "dir", ".", "")
	fs.StringVar(&o.vault, "vault", os.Getenv("OP_VAULT"), "")
	fs.StringVar(&o.out, "out", "", "")
	fs.DurationVar(&o.timeout, "timeout", 60*time.Second, "")
	fs.BoolVar(&o.used, "used", false, "")
	fs.BoolVar(&o.overwrite, "overwrite", false, "")
	fs.BoolVar(&o.dryRun, "dry-run", false, "")
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if len(o.files) == 0 {
		o.files = stringList{"compose.yaml"}
	}
	return o, pos, nil
}

func checkStackName(s string) error {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") ||
		strings.ContainsAny(s, "/\\\x00\n\r") {
		return fmt.Errorf("invalid stack name %q", s)
	}
	return nil
}

// stackEnv reads the stack's own env files: the variables set there.
func stackEnv(o *options) (map[string]bool, error) {
	files := o.envFiles
	explicit := len(files) > 0
	if !explicit {
		files = stringList{".env"}
	}
	set := map[string]bool{}
	for _, f := range files {
		vars, err := readEnvFile(inDir(o.dir, f))
		if errors.Is(err, os.ErrNotExist) && !explicit {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading env file %s: %w", f, err)
		}
		for k := range vars {
			set[k] = true
		}
	}
	return set, nil
}
