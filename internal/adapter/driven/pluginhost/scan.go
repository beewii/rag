package pluginhost

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// namePattern is a plugin name, with at most maxNameLength bytes: lower-case
// letters, digits and single hyphens, starting with a letter and not ending
// with a hyphen, so its variable form never holds the "__" that ends it in
// RAG_PLUGIN_ keys.
var namePattern = regexp.MustCompile(`^[a-z](?:-?[a-z0-9])*$`)

const maxNameLength = 63

type candidate struct {
	name string
	path string
}

// scan lists the plugin candidates directly in dir and returns its resolved
// absolute path. The error wraps fs.ErrNotExist when dir is missing.
func scan(dir string, logger *slog.Logger) (string, []candidate, error) {
	// Every link on the way is checked before it is followed: a link in a
	// directory others can write could be replaced by one of theirs. The
	// directory scanned is the one this walk reached.
	root, err := resolveChecked(dir)
	if err != nil {
		return "", nil, err
	}
	if err := checkDirectory(root); err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, err
	}
	var candidates []candidate
	for _, entry := range entries {
		found, err := inspect(root, entry.Name())
		if err != nil {
			logger.Warn("plugin skipped", "file", entry.Name(), "reason", err.Error())
			continue
		}
		candidates = append(candidates, found)
	}
	return root, candidates, nil
}

// checkDirectory refuses a plugins directory writable by group or others:
// replacing a file needs write access to the directory only. An ancestor
// writable by them could swap the whole directory, unless its sticky bit
// restricts renames to the owner, as on /tmp.
func checkDirectory(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("the plugins directory is writable by group or others")
	}
	if !trustedOwner(info) {
		return errors.New("the plugins directory is owned by another account")
	}
	return checkAncestors(root)
}

// resolveChecked resolves path one component at a time, as the kernel does:
// it follows each link itself and applies ".." to the directory reached, not
// to the text. It refuses any directory it passes through, the ones holding
// a link included, that is writable by group or others without the sticky
// bit, and returns the directory reached.
func resolveChecked(path string) (string, error) {
	if !filepath.IsAbs(path) {
		working, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = working + string(filepath.Separator) + path
	}
	pending := strings.Split(path, string(filepath.Separator))
	current, links := string(filepath.Separator), 0
	for len(pending) > 0 {
		component := pending[0]
		pending = pending[1:]
		switch component {
		case "", ".":
			continue
		case "..":
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, component)
		info, err := os.Lstat(next)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// The owner of a link may repoint it at any time, even in a
			// sticky directory.
			if !trustedOwner(info) {
				return "", fmt.Errorf("the symbolic link %s on the plugins directory path is owned by another account", next)
			}
			if links++; links > 40 {
				return "", errors.New("too many symbolic links in the plugins directory path")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				current = string(filepath.Separator)
			}
			pending = append(strings.Split(target, string(filepath.Separator)), pending...)
			continue
		}
		if remaining(pending) {
			switch {
			case !info.IsDir():
				return "", fmt.Errorf("%s on the plugins directory path is not a directory", next)
			case info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0:
				return "", fmt.Errorf("the directory %s on the plugins directory path is writable by group or others", next)
			case !trustedOwner(info):
				return "", fmt.Errorf("the directory %s on the plugins directory path is owned by another account", next)
			}
		}
		current = next
	}
	return current, nil
}

// remaining reports whether a component other than "" or "." is left, so the
// directory reached so far is a parent of the result.
func remaining(pending []string) bool {
	for _, component := range pending {
		if component != "" && component != "." {
			return true
		}
	}
	return false
}

// checkAncestors refuses a parent of path writable by group or others
// without the sticky bit.
func checkAncestors(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("the parent directory %s of the plugins directory is writable by group or others", dir)
		}
		if !trustedOwner(info) {
			return fmt.Errorf("the parent directory %s of the plugins directory is owned by another account", dir)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return nil
		}
	}
}

// inspect checks one directory entry; restarts call it again after
// checkDirectory, so a binary replaced since Start is checked before it runs.
func inspect(root, name string) (candidate, error) {
	if len(name) > maxNameLength || !namePattern.MatchString(name) {
		return candidate{}, errors.New("the file name is not a plugin name")
	}
	// Only the directory itself is checked for writers, so a link must point
	// straight at a file directly in it: a hop elsewhere could be repointed
	// by another account, and the target gets the variables of this name.
	resolved := filepath.Join(root, name)
	entry, err := os.Lstat(resolved)
	if err != nil {
		return candidate{}, fmt.Errorf("stat: %w", err)
	}
	if entry.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(resolved)
		if err != nil {
			return candidate{}, fmt.Errorf("read link: %w", err)
		}
		// The target is checked as the kernel reads it: an unclean one, such
		// as missing/../binary, would be cleaned into a file of the directory
		// the kernel never resolves it to.
		if filepath.Clean(target) != target {
			return candidate{}, errors.New("the symbolic link target is not a clean path")
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		if resolved = target; filepath.Dir(resolved) != root {
			return candidate{}, errors.New("the symbolic link points outside the plugins directory")
		}
		if hop, err := os.Lstat(resolved); err != nil {
			return candidate{}, fmt.Errorf("stat link target: %w", err)
		} else if hop.Mode()&os.ModeSymlink != 0 {
			return candidate{}, errors.New("the symbolic link points at another link")
		}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return candidate{}, fmt.Errorf("stat: %w", err)
	}
	switch mode := info.Mode(); {
	case !mode.IsRegular():
		return candidate{}, errors.New("not a regular file")
	case mode.Perm()&0o111 == 0:
		return candidate{}, errors.New("not executable")
	case mode.Perm()&0o022 != 0:
		return candidate{}, errors.New("writable by group or others")
	case !trustedOwner(info):
		return candidate{}, errors.New("owned by another account")
	}
	return candidate{name: name, path: resolved}, nil
}
