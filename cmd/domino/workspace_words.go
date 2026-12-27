// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"strings"
	"unicode/utf8"
)

// Keep the quote and escape rules used by 1.x shlex.split. Punctuation
// belongs to the name, including pipes, parentheses and URL query strings.
// Completion also needs the byte offset of an unfinished quoted argument.
func workspaceWords(line string, partial bool) ([]string, int, error) {
	var words []string
	var word strings.Builder
	var quote rune
	start := -1
	escape := false
	for i, r := range line {
		if escape {
			if quote == '"' && r != '"' && r != '\\' {
				word.WriteByte('\\')
			}
			word.WriteRune(r)
			escape = false
			continue
		}
		if quote == 0 && (r == ' ' || r == '\t' || r == '\r' || r == '\n') {
			if start >= 0 {
				words = append(words, word.String())
				word.Reset()
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch {
		case r == '\\' && quote != '\'':
			escape = true
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '\'' || r == '"'):
			quote = r
		default:
			word.WriteRune(r)
		}
	}
	if !partial && (escape || quote != 0) {
		return nil, 0, errUsage
	}
	if start >= 0 || partial {
		words = append(words, word.String())
	}
	if start < 0 {
		start = len(line)
	}
	return words, start, nil
}

func (a *app) completeWorkspace(line string, pos int, key rune) (string, int, bool) {
	if key != '\t' || pos < 0 || pos > len(line) || !utf8.ValidString(line[:pos]) {
		return line, pos, false
	}
	words, start, _ := workspaceWords(line[:pos], true)
	slash := strings.HasPrefix(words[0], "/")
	words[0] = strings.TrimPrefix(words[0], "/")
	var matches []string
	if len(words) == 1 {
		for _, cmd := range strings.Fields(workspaceCommands) {
			if strings.HasPrefix(cmd, words[0]) {
				matches = append(matches, cmd)
			}
		}
	} else {
		_, matches = a.complete(words)
		if len(words) == 2 {
			var extras string
			switch words[0] {
			case "upgrade":
				extras = "check mihomo geo auto"
			case "mode":
				extras = "rule global direct"
			case "connections":
				extras = "--list --choose"
			case "rules":
				extras = "--list --search"
			case "providers":
				extras = "proxy rule"
			case "traffic":
				extras = "--inline"
			case "scan":
				extras = "--all"
			case "uninstall":
				extras = "--confirm"
			}
			for _, extra := range strings.Fields(extras) {
				if strings.HasPrefix(extra, words[1]) {
					matches = append(matches, extra)
				}
			}
		}
	}
	if len(matches) == 0 {
		return line, pos, false
	}
	value := matches[0]
	for _, match := range matches[1:] {
		for !strings.HasPrefix(match, value) {
			_, n := utf8.DecodeLastRuneInString(value)
			value = value[:len(value)-n]
		}
	}
	if len(matches) > 1 && len(value) <= len(words[len(words)-1]) {
		return line, pos, false
	}
	if strings.ContainsAny(value, " \t'\"\\") {
		value = "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
	}
	if len(words) == 1 && slash {
		value = "/" + value
	}
	if len(matches) == 1 {
		value += " "
	}
	return line[:start] + value + line[pos:], start + len(value), true
}
