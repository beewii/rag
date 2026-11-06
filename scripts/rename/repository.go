package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var excludedDirectories = map[string]struct{}{
	".cache":        {},
	".git":          {},
	".mypy_cache":   {},
	".npm":          {},
	".pytest_cache": {},
	".ruff_cache":   {},
	".tmp":          {},
	"__pycache__":   {},
	"bin":           {},
	"cache":         {},
	"caches":        {},
	"node_modules":  {},
	"tools":         {},
}

type repositoryEntry struct {
	relative string
	isDir    bool
	mode     fs.FileMode
	data     []byte
	binary   bool
}

type fileChange struct {
	relative string
	oldData  []byte
	newData  []byte
	mode     fs.FileMode
}

type pathMove struct {
	from      string
	to        string
	previewTo string
}

type renamePlan struct {
	root            string
	oldIdentity     identity
	newIdentity     identity
	replacements    []replacement
	changes         []fileChange
	moves           []pathMove
	oldManifestData []byte
	manifestData    []byte
	manifestMode    fs.FileMode
}

func prepareRename(root string, oldIdentity, newIdentity identity) (*renamePlan, error) {
	if err := newIdentity.validate(); err != nil {
		return nil, fmt.Errorf("validate new identity: %w", err)
	}
	if oldIdentity == newIdentity {
		return nil, fmt.Errorf("the new identity is identical to the current identity")
	}

	manifestPath := filepath.Join(root, manifestName)
	oldManifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", manifestName, err)
	}
	manifestInfo, err := os.Stat(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", manifestName, err)
	}
	manifestData, err := newIdentity.json()
	if err != nil {
		return nil, err
	}

	replacements := replacementsFor(oldIdentity, newIdentity)
	replacer := newStringReplacer(replacements)
	entries, err := collectEntries(root)
	if err != nil {
		return nil, err
	}

	plan := &renamePlan{
		root:            root,
		oldIdentity:     oldIdentity,
		newIdentity:     newIdentity,
		replacements:    replacements,
		oldManifestData: oldManifestData,
		manifestData:    manifestData,
		manifestMode:    manifestInfo.Mode(),
	}

	destinations := make(map[string]string)
	for _, entry := range entries {
		finalRelative := filepath.ToSlash(replacer.Replace(entry.relative))
		if finalRelative == "" || finalRelative == "." || strings.HasPrefix(finalRelative, "../") || filepath.IsAbs(finalRelative) {
			return nil, fmt.Errorf("replacement would move %q outside the repository", entry.relative)
		}
		if previous, exists := destinations[finalRelative]; exists && previous != entry.relative {
			return nil, fmt.Errorf("path collision: %q and %q would both become %q", previous, entry.relative, finalRelative)
		}
		destinations[finalRelative] = entry.relative

		if !entry.isDir && !entry.binary && entry.relative != manifestName {
			newData := []byte(replacer.Replace(string(entry.data)))
			if !bytes.Equal(entry.data, newData) {
				plan.changes = append(plan.changes, fileChange{
					relative: entry.relative,
					oldData:  entry.data,
					newData:  newData,
					mode:     entry.mode,
				})
			}
		}

		base := filepath.Base(filepath.FromSlash(entry.relative))
		newBase := replacer.Replace(base)
		if base != newBase {
			parent := filepath.Dir(filepath.FromSlash(entry.relative))
			immediateDestination := filepath.Join(parent, newBase)
			if _, statErr := os.Lstat(filepath.Join(root, immediateDestination)); statErr == nil {
				return nil, fmt.Errorf("path collision: destination %q already exists", filepath.ToSlash(immediateDestination))
			} else if !errors.Is(statErr, fs.ErrNotExist) {
				return nil, fmt.Errorf("check destination %q: %w", filepath.ToSlash(immediateDestination), statErr)
			}
			plan.moves = append(plan.moves, pathMove{
				from:      entry.relative,
				to:        filepath.ToSlash(immediateDestination),
				previewTo: finalRelative,
			})
		}
	}

	sort.SliceStable(plan.moves, func(i, j int) bool {
		leftDepth := strings.Count(plan.moves[i].from, "/")
		rightDepth := strings.Count(plan.moves[j].from, "/")
		if leftDepth == rightDepth {
			return len(plan.moves[i].from) > len(plan.moves[j].from)
		}
		return leftDepth > rightDepth
	})

	if err := plan.auditPrepared(entries, replacer); err != nil {
		return nil, err
	}
	return plan, nil
}

func collectEntries(root string) ([]repositoryEntry, error) {
	var entries []repositoryEntry
	err := filepath.WalkDir(root, func(path string, dirEntry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("resolve repository path %q: %w", path, err)
		}
		relative = filepath.ToSlash(relative)
		if dirEntry.IsDir() && isExcludedDirectory(relative, dirEntry.Name()) {
			return filepath.SkipDir
		}
		if isCompiledAsset(relative) {
			if dirEntry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := dirEntry.Info()
		if err != nil {
			return fmt.Errorf("stat %q: %w", relative, err)
		}
		entry := repositoryEntry{relative: relative, isDir: dirEntry.IsDir(), mode: info.Mode()}
		if !entry.isDir {
			if !info.Mode().IsRegular() {
				entry.binary = true
				entries = append(entries, entry)
				return nil
			}
			entry.data, err = os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read %q: %w", relative, err)
			}
			entry.binary = bytes.IndexByte(entry.data, 0) >= 0
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan repository: %w", err)
	}
	return entries, nil
}

func isExcludedDirectory(relative, name string) bool {
	if _, excluded := excludedDirectories[name]; excluded {
		return true
	}
	return filepath.ToSlash(relative) == "assets/vendor"
}

func isCompiledAsset(relative string) bool {
	return filepath.ToSlash(relative) == "assets/css/output.css"
}

func (plan *renamePlan) auditPrepared(entries []repositoryEntry, replacer *strings.Replacer) error {
	changes := make(map[string][]byte, len(plan.changes))
	for _, change := range plan.changes {
		changes[change.relative] = change.newData
	}
	for _, entry := range entries {
		finalRelative := filepath.ToSlash(replacer.Replace(entry.relative))
		if old := firstOldVariant(finalRelative, plan.replacements); old != "" {
			return fmt.Errorf("prepared path %q still contains old variant %q", finalRelative, old)
		}
		if entry.isDir || entry.binary || entry.relative == manifestName {
			continue
		}
		data := entry.data
		if changed, exists := changes[entry.relative]; exists {
			data = changed
		}
		if old := firstOldVariant(string(data), plan.replacements); old != "" {
			return fmt.Errorf("prepared file %q still contains old variant %q", finalRelative, old)
		}
	}
	if old := firstOldVariant(string(plan.manifestData), plan.replacements); old != "" {
		return fmt.Errorf("prepared %s still contains old variant %q", manifestName, old)
	}
	return nil
}

func firstOldVariant(value string, replacements []replacement) string {
	for _, replacement := range replacements {
		if strings.Contains(value, replacement.old) {
			return replacement.old
		}
	}
	return ""
}

func (plan *renamePlan) apply() error {
	appliedChanges := 0
	appliedMoves := 0
	manifestWritten := false

	rollback := func(cause error) error {
		var rollbackErrors []error
		if manifestWritten {
			if err := atomicWrite(filepath.Join(plan.root, manifestName), plan.oldManifestData, plan.manifestMode); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("restore manifest: %w", err))
			}
		}
		for index := appliedMoves - 1; index >= 0; index-- {
			move := plan.moves[index]
			if err := os.Rename(filepath.Join(plan.root, filepath.FromSlash(move.to)), filepath.Join(plan.root, filepath.FromSlash(move.from))); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("restore path %q: %w", move.from, err))
			}
		}
		for index := appliedChanges - 1; index >= 0; index-- {
			change := plan.changes[index]
			if err := atomicWrite(filepath.Join(plan.root, filepath.FromSlash(change.relative)), change.oldData, change.mode); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("restore file %q: %w", change.relative, err))
			}
		}
		if len(rollbackErrors) == 0 {
			return cause
		}
		return errors.Join(append([]error{cause}, rollbackErrors...)...)
	}

	for _, change := range plan.changes {
		if err := atomicWrite(filepath.Join(plan.root, filepath.FromSlash(change.relative)), change.newData, change.mode); err != nil {
			return rollback(fmt.Errorf("write %q: %w", change.relative, err))
		}
		appliedChanges++
	}
	for _, move := range plan.moves {
		if err := os.Rename(filepath.Join(plan.root, filepath.FromSlash(move.from)), filepath.Join(plan.root, filepath.FromSlash(move.to))); err != nil {
			return rollback(fmt.Errorf("move %q to %q: %w", move.from, move.to, err))
		}
		appliedMoves++
	}
	if err := atomicWrite(filepath.Join(plan.root, manifestName), plan.manifestData, plan.manifestMode); err != nil {
		return rollback(fmt.Errorf("update %s: %w", manifestName, err))
	}
	manifestWritten = true
	if err := plan.auditApplied(); err != nil {
		return rollback(err)
	}
	return nil
}

func (plan *renamePlan) auditApplied() error {
	entries, err := collectEntries(plan.root)
	if err != nil {
		return fmt.Errorf("audit renamed repository: %w", err)
	}
	for _, entry := range entries {
		if old := firstOldVariant(entry.relative, plan.replacements); old != "" {
			return fmt.Errorf("audit failed: path %q contains old variant %q", entry.relative, old)
		}
		if entry.isDir || entry.binary {
			continue
		}
		if old := firstOldVariant(string(entry.data), plan.replacements); old != "" {
			return fmt.Errorf("audit failed: file %q contains old variant %q", entry.relative, old)
		}
	}
	return nil
}

func atomicWrite(path string, data []byte, mode fs.FileMode) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".rename-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
	}()
	chmodMode := mode.Perm() | mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
	if err := temporary.Chmod(chmodMode); err != nil {
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}
