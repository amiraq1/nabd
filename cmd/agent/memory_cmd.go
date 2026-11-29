package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/amiraq1/nabd/internal/memory"
	"github.com/amiraq1/nabd/internal/tools"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type memoryDeletePending struct {
	ID    string
	Kind  string
	Title string
}

const rememberSyntax = "/remember [decision:|bugfix:|handoff:|note:] <text>"

var errRememberUsage = errors.New("usage: " + rememberSyntax)

func isRememberKindToken(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func parseRememberCommandArgs(rawArgs string) (memory.SaveInput, error) {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" {
		return memory.SaveInput{}, errRememberUsage
	}

	kind := string(memory.KindNote)
	bodyText := trimmed

	if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
		prefix := trimmed[:colon]
		rest := trimmed[colon+1:]
		// Only treat "<word>: <text>" (or trailing colon) as a kind prefix so
		// URLs ("https://...") and timestamps ("12:30 ...") remain normal notes.
		hasSep := rest == "" || unicode.IsSpace(rune(rest[0]))
		if hasSep && isRememberKindToken(prefix) {
			parsedKind, err := memory.ParseKind(prefix, false)
			if err != nil {
				return memory.SaveInput{}, err
			}
			kind = string(parsedKind)
			bodyText = strings.TrimSpace(rest)
			if bodyText == "" {
				return memory.SaveInput{}, errRememberUsage
			}
		}
	}

	normBody := strings.ReplaceAll(bodyText, "\r\n", "\n")
	title, err := memory.DeriveTitleFromText(normBody)
	if err != nil {
		return memory.SaveInput{}, err
	}
	return memory.SaveInput{
		Kind:  kind,
		Title: title,
		Body:  strings.TrimSpace(normBody),
	}, nil
}

func (m uiModel) commandContext() context.Context {
	if m.lifecycle != nil && m.lifecycle.ctx != nil {
		return m.lifecycle.ctx
	}
	return context.Background()
}

func (m uiModel) handleRememberCommand(rawArgs string) (tea.Model, tea.Cmd) {
	m.clearInput()
	if m.busy || m.awaitingApproval || m.pendingDisclosure != nil {
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.t(msgMemBusySave),
		})
		m.refresh()
		return m, nil
	}
	if m.registry == nil {
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.t(msgMemNoRegistry),
		})
		m.refresh()
		return m, nil
	}

	input, err := parseRememberCommandArgs(rawArgs)
	if err != nil {
		if errors.Is(err, errRememberUsage) {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemRememberUsage, rememberSyntax)})
		} else {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemRejected, sanitizeSingleLineDisplay(err.Error()))})
		}
		m.refresh()
		return m, nil
	}

	entry, err := m.registry.RememberMemory(m.commandContext(), input)
	if err != nil {
		if entry.ID != "" {
			// Primary write succeeded, but directory sync or post-write audit raised a warning.
			m.status = m.tf(msgStatusSavedMemoryWarn, entry.ID)
			m.messages = append(m.messages, Message{
				Role:    "local",
				Content: m.tf(msgMemSavedWithWarn, entry.ID, entry.Kind, sanitizeSingleLineDisplay(err.Error())),
			})
		} else {
			m.status = m.t(msgStatusMemorySaveRejected)
			m.messages = append(m.messages, Message{
				Role:    "local",
				Content: m.tf(msgMemSaveFailed, sanitizeSingleLineDisplay(err.Error())),
			})
		}
		m.refresh()
		return m, nil
	}

	m.status = m.tf(msgStatusSavedMemory, entry.ID)
	msg := m.tf(msgMemSaved, entry.ID, entry.Kind)
	if !m.registry.MemoryDirectorySyncSupported() {
		msg += m.t(msgMemFsyncNote)
	}
	m.messages = append(m.messages, Message{
		Role:    "local",
		Content: msg,
	})
	m.refresh()
	return m, nil
}

func (m uiModel) handleMemoryCommand(rawArgs string) (tea.Model, tea.Cmd) {
	m.clearInput()
	if m.busy || m.awaitingApproval || m.pendingDisclosure != nil {
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.t(msgMemBusyAccess),
		})
		m.refresh()
		return m, nil
	}
	if m.registry == nil {
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.t(msgMemNoRegistry),
		})
		m.refresh()
		return m, nil
	}

	trimmed := strings.TrimSpace(rawArgs)
	ctx := m.commandContext()
	if trimmed == "" {
		entries, total, err := m.registry.ListMemories(ctx, 10)
		if err != nil {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemError, sanitizeSingleLineDisplay(err.Error()))})
		} else {
			m.messages = append(m.messages, Message{Role: "local", Content: formatMemoryListDisplayLang(entries, total, m.viewport.Width, m.activeLang())})
		}
		m.refresh()
		return m, nil
	}

	sub := trimmed
	subArgs := ""
	if idx := strings.IndexAny(trimmed, " \t\r\n"); idx >= 0 {
		sub = trimmed[:idx]
		subArgs = strings.TrimSpace(trimmed[idx+1:])
	}

	switch strings.ToLower(sub) {
	case "search":
		if subArgs == "" {
			m.messages = append(m.messages, Message{Role: "local", Content: m.t(msgMemSearchUsage)})
			m.refresh()
			return m, nil
		}
		resp, err := m.registry.SearchMemories(ctx, subArgs, "", 5)
		if err != nil {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemSearchFailed, sanitizeSingleLineDisplay(err.Error()))})
		} else {
			m.messages = append(m.messages, Message{Role: "local", Content: formatMemorySearchDisplayLang(resp, m.viewport.Width, m.activeLang())})
		}
		m.refresh()
		return m, nil

	case "delete":
		if subArgs == "" || strings.ContainsAny(subArgs, " \t\r\n") {
			m.messages = append(m.messages, Message{Role: "local", Content: m.t(msgMemDeleteUsage)})
			m.refresh()
			return m, nil
		}
		if err := memory.ValidateID(subArgs); err != nil {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemDeleteError, sanitizeSingleLineDisplay(err.Error()))})
			m.refresh()
			return m, nil
		}
		entry, err := m.registry.GetMemory(ctx, subArgs)
		if err != nil {
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemDeleteError, sanitizeSingleLineDisplay(err.Error()))})
			m.refresh()
			return m, nil
		}
		safeTitle := sanitizeSingleLineDisplay(entry.Title)
		m.memoryDeleteConfirm = &memoryDeletePending{
			ID:    entry.ID,
			Kind:  string(entry.Kind),
			Title: safeTitle,
		}
		m.status = m.t(msgStatusConfirmMemoryDelete)
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.tf(msgMemDeleteConfirm, entry.ID, entry.Kind, safeTitle),
		})
		m.refresh()
		return m, nil

	default:
		m.messages = append(m.messages, Message{
			Role:    "local",
			Content: m.t(msgMemUsage),
		})
		m.refresh()
		return m, nil
	}
}

func (m *uiModel) resolveMemoryDeleteConfirm(key string) {
	pending := m.memoryDeleteConfirm
	m.memoryDeleteConfirm = nil
	if pending == nil {
		return
	}
	if key == "y" || key == "yes" {
		if m.registry == nil {
			m.status = m.t(msgStatusMemoryError)
			m.messages = append(m.messages, Message{Role: "local", Content: m.t(msgMemDeleteNoReg)})
			return
		}
		removed, err := m.registry.DeleteMemory(m.commandContext(), pending.ID)
		if err != nil {
			if removed.ID != "" {
				m.status = m.tf(msgStatusDeletedMemoryWarn, removed.ID)
				m.messages = append(m.messages, Message{
					Role:    "local",
					Content: m.tf(msgMemDeletedWithWarn, removed.ID, removed.Kind, sanitizeSingleLineDisplay(err.Error())),
				})
				return
			}
			m.status = m.t(msgStatusMemoryDeleteFailed)
			m.messages = append(m.messages, Message{Role: "local", Content: m.tf(msgMemDeleteFailed, sanitizeSingleLineDisplay(err.Error()))})
			return
		}
		m.status = m.tf(msgStatusDeletedMemory, removed.ID)
		msg := m.tf(msgMemDeleted, removed.ID, removed.Kind)
		if !m.registry.MemoryDirectorySyncSupported() {
			msg += m.t(msgMemFsyncNote)
		}
		m.messages = append(m.messages, Message{Role: "local", Content: msg})
		return
	}

	if m.registry != nil {
		_ = m.registry.RecordMemoryDeleteDenied(pending.ID)
	}
	m.status = m.t(msgStatusMemoryDeleteCancel)
	m.messages = append(m.messages, Message{
		Role:    "local",
		Content: m.tf(msgMemDeleteCancelled, pending.ID),
	})
}

func formatMemoryListDisplay(entries []memory.Entry, total int, width int) string {
	return formatMemoryListDisplayLang(entries, total, width, langEN)
}

func formatMemoryListDisplayLang(entries []memory.Entry, total int, width int, lang uiLang) string {
	if len(entries) == 0 {
		return tr(lang, msgMemListEmpty)
	}
	avail := memoryLocalWidth(width)
	var b strings.Builder
	b.WriteString(trf(lang, msgMemListHeader, len(entries), total))
	for _, e := range entries {
		title := sanitizeSingleLineDisplay(e.Title)
		date := sanitizeSingleLineDisplay(e.CreatedAt)
		if len(date) >= 10 {
			date = date[:10]
		}
		header := fmt.Sprintf("  %s [%s] %s", e.ID, e.Kind, date)
		oneLine := header + " - " + title
		if avail >= 52 && lipgloss.Width(oneLine) <= avail {
			b.WriteByte('\n')
			b.WriteString(oneLine)
		} else {
			b.WriteByte('\n')
			b.WriteString(truncateEndWithEllipsis(header, avail))
			b.WriteByte('\n')
			b.WriteString("    " + truncateEndWithEllipsis(title, max(12, avail-4)))
		}
		if len(e.Tags) > 0 {
			tagsLine := trf(lang, msgMemListTags, sanitizeSingleLineDisplay(strings.Join(e.Tags, ", ")))
			b.WriteByte('\n')
			b.WriteString(truncateEndWithEllipsis(tagsLine, avail))
		}
	}
	b.WriteString("\n" + tr(lang, msgMemListCommands))
	return b.String()
}

func formatMemorySearchDisplay(resp memory.SearchResponse, width int) string {
	return formatMemorySearchDisplayLang(resp, width, langEN)
}

func formatMemorySearchDisplayLang(resp memory.SearchResponse, width int, lang uiLang) string {
	if resp.Returned == 0 {
		return tr(lang, msgMemSearchEmpty)
	}
	avail := memoryLocalWidth(width)
	var b strings.Builder
	if resp.Truncated {
		b.WriteString(trf(lang, msgMemSearchHeaderTrunc, resp.Returned, resp.TotalMatches))
	} else {
		b.WriteString(trf(lang, msgMemSearchHeader, resp.Returned, resp.TotalMatches))
	}
	for _, m := range resp.Results {
		title := sanitizeSingleLineDisplay(m.Title)
		snippet := sanitizeSingleLineDisplay(m.Body)
		header := fmt.Sprintf("  %s [%s] %.2f", m.ID, m.Kind, m.Score)
		b.WriteByte('\n')
		b.WriteString(truncateEndWithEllipsis(header, avail))
		b.WriteByte('\n')
		b.WriteString("    " + truncateEndWithEllipsis(title, max(12, avail-4)))
		if snippet != "" && snippet != title {
			b.WriteByte('\n')
			b.WriteString("    " + truncateEndWithEllipsis(snippet, max(12, avail-4)))
		}
	}
	return b.String()
}

func memoryLocalWidth(width int) int {
	if width <= 0 {
		return 77
	}
	avail := width - 3 // Role "local" prepends "│  " (3 columns)
	if avail < 20 {
		return 20
	}
	return avail
}

// Keep unused tools import check happy if refactored; verify AuditWarningError type reference.
var _ = (*tools.AuditWarningError)(nil)
