package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var errNoLicense = errors.New("no license file found")

var (
	licenseName = regexp.MustCompile(`(?i)^(un)?licen[sc]e([-._].*)?$|^copying([-._].*)?$`)
	// What goes along with a license but doesn't stand in for one.
	noticeName = regexp.MustCompile(`(?i)^(notice|patents|third[-_]?party)([-._].*)?$`)
	codeName   = regexp.MustCompile(`(?i)\.(go|[cm]?[jt]s|json)$`)
)

// licenseFiles reads the license files in dir, naming each relative to root, and the notices beside
// them. A license comes first. It answers errNoLicense when there is none, whatever notices there are.
func licenseFiles(root, dir string) ([]licenseText, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var licenses, notices []licenseText
	for _, entry := range entries {
		name := entry.Name()
		isLicense := licenseName.MatchString(name)
		if entry.IsDir() || codeName.MatchString(name) || !isLicense && !noticeName.MatchString(name) {
			continue
		}
		path := filepath.Join(dir, name)
		body, err := readText(path)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(body) == "" {
			return nil, fmt.Errorf("%s is empty", path)
		}
		text := licenseText{file: relative(root, path), body: strings.Trim(body, "\n")}
		if isLicense {
			licenses = append(licenses, text)
		} else {
			notices = append(notices, text)
		}
	}
	if len(licenses) == 0 {
		return nil, fmt.Errorf("%w in %s", errNoLicense, dir)
	}
	return append(licenses, notices...), nil
}

// Words that only a license's own text has. A comment that merely names a license doesn't have them.
var licenseWords = []string{"Permission is hereby granted", "Redistributions in binary form"}

// addLicenseComments adds the licenses written out in the comments of source files, which is where
// code copied from another project often keeps its license. One that texts already holds isn't added
// again.
func addLicenseComments(texts []licenseText, root string, sources []string) ([]licenseText, error) {
	known := make([]string, len(texts))
	for i, text := range texts {
		known[i] = oneLine(text.body)
	}
	for _, path := range sources {
		body, err := readText(path)
		if err != nil {
			return nil, err
		}
		for _, comment := range comments(body) {
			words := oneLine(comment)
			if !slices.ContainsFunc(licenseWords, func(s string) bool { return strings.Contains(words, s) }) ||
				slices.ContainsFunc(known, func(s string) bool { return strings.Contains(s, words) }) {
				continue
			}
			known = append(known, words)
			texts = append(texts, licenseText{file: relative(root, path), body: comment})
		}
	}
	return texts, nil
}

// comments is the comments of a Go or JavaScript file that start a line, without their markers.
// Comments on lines that follow each other count as one.
func comments(source string) []string {
	var found, current []string
	inBlock := false
	for line := range strings.Lines(source + "\n\n") {
		text := strings.TrimSpace(line)
		switch {
		case inBlock:
			text, inBlock = blockLine(strings.TrimPrefix(text, "*"), text)
		case strings.HasPrefix(text, "//"):
			text = strings.TrimPrefix(text, "//")
		case strings.HasPrefix(text, "/*"):
			text = strings.TrimLeft(text[2:], "*!-")
			text, inBlock = blockLine(text, text)
		default:
			if comment := strings.Trim(strings.Join(current, "\n"), "\n"); comment != "" {
				found = append(found, comment)
			}
			current = nil
			continue
		}
		current = append(current, strings.TrimRight(strings.TrimPrefix(text, " "), " \t"))
	}
	return found
}

// blockLine is one line of a /* */ comment up to its end, and whether the comment goes on after it.
// raw is the line with its leading * still there, since that can be the one that ends the comment.
func blockLine(text, raw string) (string, bool) {
	if strings.HasPrefix(raw, "*/") {
		return "", false
	}
	before, _, ended := strings.Cut(text, "*/")
	return before, !ended
}

// readText reads a file the way every other one is read, whichever line endings it has.
func readText(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(body) {
		return "", fmt.Errorf("%s is not UTF-8", path)
	}
	text := strings.TrimPrefix(string(body), "\ufeff")
	return strings.ReplaceAll(text, "\r\n", "\n"), nil
}

func relative(root, path string) string {
	return filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator)))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
