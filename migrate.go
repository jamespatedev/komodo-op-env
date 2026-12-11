package main

import (
	"errors"
	"fmt"
	"io"
	"sort"
)

// runMigrate copies the variables of an env file into item <stack>,
// creating it if needed. Values travel to op on stdin, never as arguments,
// and only names are printed.
func runMigrate(o *options, stack, envFile string, stdout io.Writer) error {
	vals, err := readEnvFile(envFile)
	if err != nil {
		return err
	}
	if o.used {
		plan, err := scanCompose(o.dir, stack, o.files)
		if err != nil {
			return err
		}
		for name := range vals {
			if plan.Vars[name] == nil {
				delete(vals, name)
			}
		}
	}
	names := make([]string, 0, len(vals))
	for n := range vals {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return fmt.Errorf("no variables to migrate from %s", envFile)
	}

	op, cleanup, err := newOpClient(o.vault, o.timeout)
	if err != nil {
		return err
	}
	defer cleanup()
	item, err := op.getItem(stack)
	if errors.Is(err, errNotFound) {
		item, err = nil, nil
	}
	if err != nil {
		return err
	}

	var fields []any
	if item != nil {
		if f, ok := item.Raw["fields"].([]any); ok {
			fields = f
		}
	}
	ids := map[string]bool{}
	for _, f := range fields {
		if m, ok := f.(map[string]any); ok {
			if id, ok := m["id"].(string); ok {
				ids[id] = true
			}
		}
	}

	changed := 0
	for _, name := range names {
		var status string
		var matches []map[string]any
		for _, f := range fields {
			if m, ok := f.(map[string]any); ok && m["label"] == name {
				matches = append(matches, m)
			}
		}
		switch {
		case len(matches) > 1:
			return fmt.Errorf("item %q has %d fields named %s; keep one", stack, len(matches), name)
		case len(matches) == 0:
			id := name
			for i := 2; ids[id]; i++ {
				id = fmt.Sprintf("%s_%d", name, i)
			}
			ids[id] = true
			fields = append(fields, map[string]any{
				"id": id, "type": "CONCEALED", "label": name, "value": vals[name],
			})
			status = "add"
			changed++
		case matches[0]["value"] == vals[name] || (matches[0]["value"] == nil && vals[name] == ""):
			status = "same"
		case o.overwrite:
			matches[0]["value"] = vals[name]
			status = "replace"
			changed++
		default:
			status = "keep (1Password value differs; --overwrite replaces it)"
		}
		fmt.Fprintf(stdout, "%-8s %s\n", status, name)
	}

	verb := "would write"
	if !o.dryRun {
		verb = "wrote"
	}
	switch {
	case changed == 0:
		fmt.Fprintf(stdout, "komodo-op-env: %s: item %q already up to date\n", stack, stack)
		return nil
	case o.dryRun:
	case item == nil:
		err = op.createItem(map[string]any{
			"title":    stack,
			"category": "SECURE_NOTE",
			"fields": append([]any{map[string]any{
				"id": "notesPlain", "type": "STRING", "purpose": "NOTES", "label": "notesPlain",
				"value": "Variables for Komodo stack " + stack + ", read by komodo-op-env.",
			}}, fields...),
		})
	default:
		item.Raw["fields"] = fields
		err = op.editItem(item.ID, item.Raw)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "komodo-op-env: %s: %s %d fields to item %q in vault %q\n", stack, verb, changed, stack, o.vault)
	return nil
}
