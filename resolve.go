package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
)

const sharedItem = "shared"

// Where a variable's value comes from, besides an item name.
const (
	fromEnvironment = "environment" // set in the stack's own env file
	fromDefault     = "default"     // optional: compose has a default
	fromMissing     = "MISSING"
)

type resolution struct {
	plan    *Plan
	values  map[string]string // found in 1Password
	from    map[string]string // item name, or one of the from* constants
	items   []string          // items searched, in order, with notes
	missing []string
}

// resolve looks up each variable the plan needs: field VAR in item
// <stack>, then in item `shared`. Each item is fetched at most once.
// Returns an *unreachableError if 1Password can't be reached.
func resolve(o *options, stack string, plan *Plan, env map[string]bool, op *opClient) (*resolution, error) {
	r := &resolution{plan: plan, values: map[string]string{}, from: map[string]string{}}
	var todo []string
	for _, name := range plan.Names() {
		u := plan.Vars[name]
		if len(u.Files) == 0 && env[name] {
			// Komodo passes the stack's own env file last, so it wins anyway.
			r.from[name] = fromEnvironment
			continue
		}
		todo = append(todo, name)
	}
	itemNames := []string{stack}
	if stack != sharedItem {
		itemNames = append(itemNames, sharedItem)
	}
	for _, itemName := range itemNames {
		if len(todo) == 0 {
			break
		}
		item, err := op.getItem(itemName)
		if errors.Is(err, errNotFound) {
			r.items = append(r.items, fmt.Sprintf("%q (no such item)", itemName))
			continue
		}
		if err != nil {
			return nil, err
		}
		r.items = append(r.items, fmt.Sprintf("%q", itemName))
		var rest []string
		for _, name := range todo {
			v, ok, err := item.field(name)
			if err != nil {
				return nil, err
			}
			if !ok {
				rest = append(rest, name)
				continue
			}
			r.values[name] = v
			r.from[name] = itemName
		}
		todo = rest
	}
	for _, name := range todo {
		u := plan.Vars[name]
		switch {
		case len(u.Files) == 0 && env[name]:
			r.from[name] = fromEnvironment
		case !u.Required:
			r.from[name] = fromDefault
		default:
			r.from[name] = fromMissing
			r.missing = append(r.missing, name)
		}
	}
	return r, nil
}

func (r *resolution) missingError(o *options, stack string) error {
	var b strings.Builder
	searched := strings.Join(r.items, " and ")
	if searched == "" {
		searched = fmt.Sprintf("%q", stack)
	}
	for i, name := range r.missing {
		if i > 0 {
			b.WriteString("\n")
		}
		u := r.plan.Vars[name]
		if len(u.Files) > 0 {
			fmt.Fprintf(&b, "%s (secret file %s) not found: no field %s in item %s in vault %q",
				name, strings.Join(u.Files, ", "), name, searched, o.vault)
		} else {
			fmt.Fprintf(&b, "%s not found: no field %s in item %s in vault %q, not set in the stack's env file, and no compose default",
				name, name, searched, o.vault)
		}
	}
	return errors.New(b.String())
}

func loadPlan(o *options, stack string) (*Plan, map[string]bool, error) {
	plan, err := scanCompose(o.dir, stack, o.files)
	if err != nil {
		return nil, nil, err
	}
	env, err := stackEnv(o)
	if err != nil {
		return nil, nil, err
	}
	return plan, env, nil
}

func runSync(o *options, stack string, stdout, stderr io.Writer) error {
	plan, env, err := loadPlan(o, stack)
	if err != nil {
		return err
	}
	op, cleanup, err := newOpClient(o.vault, o.timeout)
	if err != nil {
		return err
	}
	defer cleanup()
	r, err := resolve(o, stack, plan, env, op)
	var unreachable *unreachableError
	if errors.As(err, &unreachable) {
		return keepLastGood(o, stack, plan, env, unreachable, stdout, stderr)
	}
	if err != nil {
		return err
	}
	if len(r.missing) > 0 {
		return r.missingError(o, stack)
	}

	envValues := map[string]string{}
	type secretFile struct{ path, value string }
	var files []secretFile
	for name, v := range r.values {
		u := plan.Vars[name]
		if u.Env {
			envValues[name] = v
		}
		for _, f := range u.Files {
			files = append(files, secretFile{f, v})
		}
	}
	data, err := formatEnvFile(stack, envValues)
	if err != nil {
		return err
	}
	for _, f := range files {
		path := inDir(o.dir, f.path)
		// The directory keeps other host users out. The file itself is
		// world-readable because compose bind-mounts it as is, and the
		// container's user is often not the owner.
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("creating secret directory: %w", err)
		}
		if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("securing secret directory: %w", err)
		}
		if err := writeFileAtomic(path, []byte(f.value), 0o644); err != nil {
			return fmt.Errorf("writing secret file %s: %w", f.path, err)
		}
	}
	if err := writeFileAtomic(inDir(o.dir, o.out), data, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", o.out, err)
	}
	fmt.Fprintf(stdout, "komodo-op-env: %s: wrote %s (%d variables) and %d secret files: %s\n",
		stack, o.out, len(envValues), len(files), summary(r))
	return nil
}

// summary says how many variables came from each source.
func summary(r *resolution) string {
	counts := map[string]int{}
	var order []string
	for _, name := range r.plan.Names() {
		f := r.from[name]
		if counts[f] == 0 {
			order = append(order, f)
		}
		counts[f]++
	}
	if len(order) == 0 {
		return "no variables used"
	}
	parts := make([]string, len(order))
	for i, f := range order {
		parts[i] = fmt.Sprintf("%d from %s", counts[f], f)
	}
	return strings.Join(parts, ", ")
}

// keepLastGood handles an outage: the last written env file and secret
// files stay if they still cover every required variable.
func keepLastGood(o *options, stack string, plan *Plan, env map[string]bool, cause *unreachableError, stdout, stderr io.Writer) error {
	last, err := readEnvFile(inDir(o.dir, o.out))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("1Password unreachable (%s) and there is no previous %s to keep", cause.msg, o.out)
	}
	if err != nil {
		return fmt.Errorf("1Password unreachable (%s), and the previous %s can't be read: %w", cause.msg, o.out, err)
	}
	var missing []string
	for _, name := range plan.Names() {
		u := plan.Vars[name]
		for _, f := range u.Files {
			if _, err := os.Stat(inDir(o.dir, f)); err != nil {
				missing = append(missing, fmt.Sprintf("%s (secret file %s)", name, f))
			}
		}
		if u.Env && u.Required && !env[name] {
			if _, ok := last[name]; !ok {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("1Password unreachable (%s), and the previous %s lacks: %s",
			cause.msg, o.out, strings.Join(missing, ", "))
	}
	fmt.Fprintf(stderr, "komodo-op-env: %s: warning: 1Password unreachable (%s); keeping the previous %s and secret files\n",
		stack, cause.msg, o.out)
	return nil
}

func runCheck(o *options, stack string, stdout io.Writer) error {
	plan, env, err := loadPlan(o, stack)
	if err != nil {
		return err
	}
	op, cleanup, err := newOpClient(o.vault, o.timeout)
	if err != nil {
		return err
	}
	defer cleanup()
	r, err := resolve(o, stack, plan, env, op)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VARIABLE\tUSED AS\tFROM")
	for _, name := range plan.Names() {
		u := plan.Vars[name]
		var uses []string
		if u.Env {
			uses = append(uses, o.out)
		}
		uses = append(uses, u.Files...)
		if len(uses) == 0 {
			uses = append(uses, "-")
		}
		from := r.from[name]
		switch from {
		case fromEnvironment, fromDefault, fromMissing:
		default:
			from = "item " + from
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", name, strings.Join(uses, ", "), from)
	}
	tw.Flush()
	if len(r.missing) > 0 {
		return r.missingError(o, stack)
	}
	fmt.Fprintf(stdout, "komodo-op-env: %s: all %d variables resolve (vault %q)\n", stack, len(plan.Vars), o.vault)
	return nil
}
