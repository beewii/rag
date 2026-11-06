package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var errCancelled = errors.New("rename cancelled")

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, ""); err != nil {
		if !errors.Is(err, errCancelled) {
			fmt.Fprintf(os.Stderr, "rename: %v\n", err)
			os.Exit(1)
		}
	}
}

func run(ctx context.Context, args []string, input io.Reader, output, errorOutput io.Writer, cwd string) error {
	if len(args) == 1 && args[0] == "--help" {
		printUsage(output)
		return nil
	}
	if len(args) != 0 {
		printUsage(errorOutput)
		return fmt.Errorf("arguments are not accepted; run the command interactively")
	}
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("get working directory: %w", err)
		}
	}
	root, err := gitRoot(ctx, cwd)
	if err != nil {
		return err
	}
	if err := requireCleanGit(ctx, root); err != nil {
		return err
	}
	current, err := readManifest(root)
	if err != nil {
		return err
	}

	reader := bufio.NewReader(input)
	next, err := promptIdentity(reader, output, errorOutput, current)
	if err != nil {
		return err
	}
	plan, err := prepareRename(root, current, next)
	if err != nil {
		return fmt.Errorf("prepare rename: %w", err)
	}
	printPreview(output, plan)
	confirmed, err := promptConfirmation(reader, output)
	if err != nil {
		return err
	}
	if !confirmed {
		fmt.Fprintln(output, "Rename cancelled; no files were changed.")
		return errCancelled
	}
	if err := plan.apply(); err != nil {
		return err
	}
	fmt.Fprintf(output, "Renamed to %s (module %s, binary %s).\n", next.DisplayName, next.ModulePath, next.BinarySlug)
	fmt.Fprintln(output, "Next: review the diff, then run make setup and make verify.")
	return nil
}

func printUsage(output io.Writer) {
	fmt.Fprintln(output, "Usage: make rename")
	fmt.Fprintln(output, "       ./scripts/rename.sh")
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Interactively renames the template identity. No positional arguments or MODULE=... values are accepted.")
}

func gitRoot(ctx context.Context, cwd string) (string, error) {
	command := exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--show-toplevel")
	data, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("find Git repository root: %w", err)
	}
	return filepath.Clean(strings.TrimSpace(string(data))), nil
}

func requireCleanGit(ctx context.Context, root string) error {
	command := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=no")
	data, err := command.Output()
	if err != nil {
		return fmt.Errorf("check Git worktree: %w", err)
	}
	if strings.TrimSpace(string(data)) != "" {
		return fmt.Errorf("git worktree must be clean; commit or remove tracked changes and non-ignored untracked files first:\n%s", strings.TrimRight(string(data), "\n"))
	}
	return nil
}

func readManifest(root string) (identity, error) {
	data, err := os.ReadFile(filepath.Join(root, manifestName))
	if err != nil {
		return identity{}, fmt.Errorf("read %s: %w", manifestName, err)
	}
	var current identity
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&current); err != nil {
		return identity{}, fmt.Errorf("decode %s: %w", manifestName, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return identity{}, fmt.Errorf("decode %s: unexpected trailing data", manifestName)
	}
	if err := current.validate(); err != nil {
		return identity{}, fmt.Errorf("validate %s: %w", manifestName, err)
	}
	return current, nil
}

func promptIdentity(reader *bufio.Reader, output, errorOutput io.Writer, current identity) (identity, error) {
	displayName, err := promptValue(reader, output, errorOutput, "Application display name", current.DisplayName, validateDisplayName)
	if err != nil {
		return identity{}, err
	}
	moduleDefault := suggestModule(current.ModulePath, displayName)
	modulePath, err := promptValue(reader, output, errorOutput, "Go module path", moduleDefault, validateModulePath)
	if err != nil {
		return identity{}, err
	}
	slugDefault := suggestSlug(modulePath, displayName)
	binarySlug, err := promptValue(reader, output, errorOutput, "Binary and cmd directory slug", slugDefault, validateSlug)
	if err != nil {
		return identity{}, err
	}
	envPrefix, err := promptValue(reader, output, errorOutput, "Environment variable prefix", suggestEnvPrefix(binarySlug), validateEnvPrefix)
	if err != nil {
		return identity{}, err
	}
	postgresIdentifier, err := promptValue(reader, output, errorOutput, "PostgreSQL identifier", suggestPostgresIdentifier(binarySlug), validatePostgresIdentifier)
	if err != nil {
		return identity{}, err
	}
	return identity{
		DisplayName:        displayName,
		ModulePath:         modulePath,
		BinarySlug:         binarySlug,
		EnvPrefix:          envPrefix,
		PostgresIdentifier: postgresIdentifier,
	}, nil
}

func promptValue(reader *bufio.Reader, output, errorOutput io.Writer, label, defaultValue string, validate func(string) error) (string, error) {
	for {
		fmt.Fprintf(output, "%s [%s]: ", label, defaultValue)
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", fmt.Errorf("input closed before confirmation")
			}
			return "", fmt.Errorf("read %s: %w", label, err)
		}
		value := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if value == "" {
			value = defaultValue
		}
		if err := validate(value); err != nil {
			fmt.Fprintf(errorOutput, "Invalid %s: %v.\n", strings.ToLower(label), err)
			continue
		}
		return value, nil
	}
}

func printPreview(output io.Writer, plan *renamePlan) {
	fmt.Fprintln(output, "\nRename preview:")
	rows := []struct {
		label string
		old   string
		new   string
	}{
		{label: "Display name", old: plan.oldIdentity.DisplayName, new: plan.newIdentity.DisplayName},
		{label: "Go module", old: plan.oldIdentity.ModulePath, new: plan.newIdentity.ModulePath},
		{label: "Binary slug", old: plan.oldIdentity.BinarySlug, new: plan.newIdentity.BinarySlug},
		{label: "ENV prefix", old: plan.oldIdentity.EnvPrefix, new: plan.newIdentity.EnvPrefix},
		{label: "PostgreSQL ID", old: plan.oldIdentity.PostgresIdentifier, new: plan.newIdentity.PostgresIdentifier},
	}
	for _, row := range rows {
		fmt.Fprintf(output, "  %-13s %s -> %s\n", row.label+":", row.old, row.new)
	}
	fmt.Fprintf(output, "  Files rewritten: %d\n", len(plan.changes)+1)
	fmt.Fprintf(output, "  Paths moved: %d\n", len(plan.moves))
	for _, move := range plan.moves {
		fmt.Fprintf(output, "    %s -> %s\n", move.from, move.previewTo)
	}
}

func promptConfirmation(reader *bufio.Reader, output io.Writer) (bool, error) {
	fmt.Fprint(output, "Apply this rename? [y/N]: ")
	line, err := reader.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return false, fmt.Errorf("input closed before confirmation")
		}
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}
