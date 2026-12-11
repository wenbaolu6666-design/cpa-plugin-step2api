package cpa

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errInvalidAccountID = errors.New("invalid account id")

const studioCredentialPrefix = "step-studio-"

// Keep account IDs compatible with existing display names while requiring a
// single portable filename component on Unix and Windows.
func accountFilename(id string) (string, error) {
	if id == "" || id != strings.TrimSpace(id) || id == "." || id == ".." ||
		len(id) > 240 || !utf8.ValidString(id) || strings.ContainsAny(id, `/\:*?"<>|`) ||
		strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return "", errInvalidAccountID
	}
	suffix := strings.TrimPrefix(id, "step-")
	if suffix == "" {
		return "", errInvalidAccountID
	}
	name := studioCredentialPrefix + suffix + ".json"
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", errInvalidAccountID
	}
	return name, nil
}

func studioCredentialFileID(name string) string {
	if !strings.HasSuffix(name, ".json") {
		return ""
	}
	for _, prefix := range []string{studioCredentialPrefix, "Step-Studio-", "step2api-"} {
		if strings.HasPrefix(name, prefix) {
			return strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".json")
		}
	}
	return ""
}

func studioCredentialFiles(oauthDir string) ([]string, error) {
	entries, err := os.ReadDir(oauthDir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && studioCredentialFileID(entry.Name()) != "" {
			paths = append(paths, filepath.Join(oauthDir, entry.Name()))
		}
	}
	return paths, nil
}

// Open a directory-scoped handle before touching user-selected credentials.
func openAccountFile(oauthDir, id string) (*os.Root, string, error) {
	name, err := accountFilename(id)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(oauthDir)
	if err != nil {
		return nil, "", err
	}
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		for _, legacy := range []string{studioCredentialPrefix + id + ".json", "Step-Studio-" + id + ".json", "step2api-" + id + ".json"} {
			if legacyInfo, legacyErr := root.Lstat(legacy); legacyErr == nil {
				name, info, err = legacy, legacyInfo, nil
				break
			}
		}
	}
	if err == nil && !info.Mode().IsRegular() {
		root.Close()
		return nil, "", errInvalidAccountID
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		root.Close()
		return nil, "", err
	}
	return root, name, nil
}
