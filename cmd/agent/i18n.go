package main

import (
	"fmt"
	"strings"
)

type uiLang string

const (
	langEN    uiLang = "en"
	langAR    uiLang = "ar"
	uiLangEnv        = "NABD_LANG"
)

// parseUILang normalizes and validates a UI language code.
// Only "en" and "ar" (case-insensitive, surrounding whitespace ignored) are accepted.
func parseUILang(raw string) (uiLang, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ar":
		return langAR, true
	case "en":
		return langEN, true
	default:
		return "", false
	}
}

// resolveUILang determines the active UI language without failing startup on invalid inputs.
//
// Precedence:
//  1. Explicit CLI flag (--lang ar|en or --lang=ar|en); last valid flag wins.
//     An invalid or incomplete --lang flag is ignored safely and falls back to en.
//  2. Environment variable NABD_LANG=ar|en.
//  3. Safe default: en.
func resolveUILang(args []string, getenv func(string) string) uiLang {
	hasFlag := false
	flagLang := langEN
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--lang=") {
			hasFlag = true
			if l, ok := parseUILang(strings.TrimPrefix(arg, "--lang=")); ok {
				flagLang = l
			} else {
				flagLang = langEN
			}
			continue
		}
		if arg == "--lang" {
			hasFlag = true
			if i+1 < len(args) {
				i++
				if l, ok := parseUILang(args[i]); ok {
					flagLang = l
				} else {
					flagLang = langEN
				}
			} else {
				flagLang = langEN
			}
		}
	}
	if hasFlag {
		return flagLang
	}
	if getenv != nil {
		if l, ok := parseUILang(getenv(uiLangEnv)); ok {
			return l
		}
	}
	return langEN
}

type uiMsgKey string

const (
	// Input placeholders
	msgPlaceholderInput     uiMsgKey = "placeholder.input"
	msgPlaceholderArea      uiMsgKey = "placeholder.area"
	msgPlaceholderAreaShort uiMsgKey = "placeholder.area.short"

	// Welcome & header
	msgWelcomeSandboxOn        uiMsgKey = "welcome.sandbox.on"
	msgWelcomeSandboxOff       uiMsgKey = "welcome.sandbox.off"
	msgWelcomeSandboxOnShort   uiMsgKey = "welcome.sandbox.on.short"
	msgWelcomeSandboxOffShort  uiMsgKey = "welcome.sandbox.off.short"
	msgWelcomeWideHint         uiMsgKey = "welcome.hint.wide"
	msgWelcomeWideHintASCII    uiMsgKey = "welcome.hint.wide.ascii"
	msgWelcomeCompactHint      uiMsgKey = "welcome.hint.compact"
	msgWelcomeCompactHintASCII uiMsgKey = "welcome.hint.compact.ascii"
	msgHeaderAutoReadOnly      uiMsgKey = "header.auto.readonly"
	msgHeaderAutoAll           uiMsgKey = "header.auto.all"
	msgHeaderIter              uiMsgKey = "header.iter"

	// Footer & status strings
	msgStatusReady               uiMsgKey = "status.ready"
	msgStatusThinking            uiMsgKey = "status.thinking"
	msgStatusStreaming           uiMsgKey = "status.streaming"
	msgStreamFallbackNotice      uiMsgKey = "local.stream_fallback"
	msgStreamPartial             uiMsgKey = "local.stream_partial"
	msgStatusAnalyzing           uiMsgKey = "status.analyzing"
	msgStatusError               uiMsgKey = "status.error"
	msgStatusCancelled           uiMsgKey = "status.cancelled"
	msgStatusExecuting           uiMsgKey = "status.executing"
	msgStatusRunning             uiMsgKey = "status.running"
	msgStatusApprovalRequired    uiMsgKey = "status.approval_required"
	msgStatusReviewDisclosure    uiMsgKey = "status.review_disclosure"
	msgStatusScrollToEndBeforeY  uiMsgKey = "status.scroll_to_end"
	msgStatusIterationLimit      uiMsgKey = "status.iteration_limit"
	msgStatusBlockedRepeat       uiMsgKey = "status.blocked_repeat"
	msgStatusNoToolToExpand      uiMsgKey = "status.no_tool_expand"
	msgStatusAutoApproval        uiMsgKey = "status.auto_approval"
	msgStatusAutoUnchanged       uiMsgKey = "status.auto_unchanged"
	msgStatusConfirmAutoAll      uiMsgKey = "status.confirm_auto_all"
	msgStatusCopying             uiMsgKey = "status.copying"
	msgStatusClipboardError      uiMsgKey = "status.clipboard_error"
	msgStatusSavedMemoryWarn     uiMsgKey = "status.saved_memory_warn"
	msgStatusMemorySaveRejected  uiMsgKey = "status.memory_save_rejected"
	msgStatusSavedMemory         uiMsgKey = "status.saved_memory"
	msgStatusConfirmMemoryDelete uiMsgKey = "status.confirm_memory_delete"
	msgStatusMemoryError         uiMsgKey = "status.memory_error"
	msgStatusDeletedMemoryWarn   uiMsgKey = "status.deleted_memory_warn"
	msgStatusMemoryDeleteFailed  uiMsgKey = "status.memory_delete_failed"
	msgStatusDeletedMemory       uiMsgKey = "status.deleted_memory"
	msgStatusMemoryDeleteCancel  uiMsgKey = "status.memory_delete_cancelled"

	msgWorkedSec             uiMsgKey = "footer.worked.s"
	msgWorkedMinSec          uiMsgKey = "footer.worked.ms"
	msgWorkedHourMinSec      uiMsgKey = "footer.worked.hms"
	msgFooterDiscBottomFull  uiMsgKey = "footer.disc.bottom.full"
	msgFooterDiscBottomShort uiMsgKey = "footer.disc.bottom.short"
	msgFooterDiscScrollFull  uiMsgKey = "footer.disc.scroll.full"
	msgFooterDiscScrollShort uiMsgKey = "footer.disc.scroll.short"
	msgFooterApprovalHint    uiMsgKey = "footer.approval.hint"
	msgFooterHintFull        uiMsgKey = "footer.hint.full"
	msgFooterHintExpand      uiMsgKey = "footer.hint.expand"
	msgFooterHintCancel      uiMsgKey = "footer.hint.cancel"
	msgFooterHintBasic       uiMsgKey = "footer.hint.basic"
	msgFooterHintMinimal     uiMsgKey = "footer.hint.minimal"

	// Slash palette
	msgSlashDescStatus     uiMsgKey = "slash.desc.status"
	msgSlashDescTools      uiMsgKey = "slash.desc.tools"
	msgSlashDescAuto       uiMsgKey = "slash.desc.auto"
	msgSlashDescClear      uiMsgKey = "slash.desc.clear"
	msgSlashDescCopy       uiMsgKey = "slash.desc.copy"
	msgSlashDescCompact    uiMsgKey = "slash.desc.compact"
	msgSlashDescHelp       uiMsgKey = "slash.desc.help"
	msgSlashDescSkills     uiMsgKey = "slash.desc.skills"
	msgSlashDescSkill      uiMsgKey = "slash.desc.skill"
	msgSlashDescRemember   uiMsgKey = "slash.desc.remember"
	msgSlashDescMemory     uiMsgKey = "slash.desc.memory"
	msgSlashDescBrowse     uiMsgKey = "slash.desc.browse"
	msgSlashProjectPrefix  uiMsgKey = "slash.project_prefix"
	msgSlashHintWide       uiMsgKey = "slash.hint.wide"
	msgSlashHintWideASCII  uiMsgKey = "slash.hint.wide.ascii"
	msgSlashHintShort      uiMsgKey = "slash.hint.short"
	msgSlashHintShortASCII uiMsgKey = "slash.hint.short.ascii"

	// /help output
	msgHelpTitle               uiMsgKey = "help.title"
	msgHelpCommandsHeader      uiMsgKey = "help.commands_header"
	msgHelpUndoDesc            uiMsgKey = "help.undo_desc"
	msgHelpExitDesc            uiMsgKey = "help.exit_desc"
	msgHelpAutoHeader          uiMsgKey = "help.auto_header"
	msgHelpAutoOffDesc         uiMsgKey = "help.auto.off"
	msgHelpAutoReadOnlyDesc    uiMsgKey = "help.auto.readonly"
	msgHelpAutoAllDesc         uiMsgKey = "help.auto.all"
	msgHelpAutoBatchNote       uiMsgKey = "help.auto.batch_note"
	msgHelpProjectCmdsDisabled uiMsgKey = "help.project.cmds_disabled"
	msgHelpProjectSkillsDis    uiMsgKey = "help.project.skills_disabled"
	msgHelpProjectCmdsHeader   uiMsgKey = "help.project.cmds_header"
	msgHelpProjectSkillsLine   uiMsgKey = "help.project.skills_line"
	msgHelpKeybindingsHeader   uiMsgKey = "help.keys_header"
	msgHelpKeyEnter            uiMsgKey = "help.key.enter"
	msgHelpKeyAltEnter         uiMsgKey = "help.key.alt_enter"
	msgHelpKeyUpDown           uiMsgKey = "help.key.up_down"
	msgHelpKeyEsc              uiMsgKey = "help.key.esc"
	msgHelpKeyCtrlO            uiMsgKey = "help.key.ctrl_o"
	msgHelpKeyCtrlC            uiMsgKey = "help.key.ctrl_c"

	// /status and /tools output
	msgStatusTitle            uiMsgKey = "status_cmd.title"
	msgStatusAutoApprove      uiMsgKey = "status_cmd.auto_approve"
	msgStatusShadowFailing    uiMsgKey = "status_cmd.shadow_failing"
	msgStatusShadowOK         uiMsgKey = "status_cmd.shadow_ok"
	msgStatusShadowDurability uiMsgKey = "status_cmd.shadow_durability"
	msgStatusProvider         uiMsgKey = "status_cmd.provider"
	msgStatusSearchGrounding  uiMsgKey = "status_cmd.search_grounding"
	msgStatusOn               uiMsgKey = "status_cmd.on"
	msgStatusOff              uiMsgKey = "status_cmd.off"
	msgStatusModel            uiMsgKey = "status_cmd.model"
	msgStatusDestination      uiMsgKey = "status_cmd.destination"
	msgStatusAPIKey           uiMsgKey = "status_cmd.api_key"
	msgStatusKeyNone          uiMsgKey = "status_cmd.key_none"
	msgStatusSandbox          uiMsgKey = "status_cmd.sandbox"
	msgStatusSandboxProven    uiMsgKey = "status_cmd.sandbox_proven"
	msgStatusSandboxDisabled  uiMsgKey = "status_cmd.sandbox_disabled"
	msgStatusREAEnabled       uiMsgKey = "status_cmd.rea_enabled"
	msgStatusREADisabled      uiMsgKey = "status_cmd.rea_disabled"
	msgStatusWebSearch        uiMsgKey = "status_cmd.web_search"
	msgStatusDisabled         uiMsgKey = "status_cmd.disabled"
	msgStatusProjectRules     uiMsgKey = "status_cmd.project_rules"
	msgStatusProjectCommands  uiMsgKey = "status_cmd.project_commands"
	msgStatusProjectSkills    uiMsgKey = "status_cmd.project_skills"
	msgStatusIteration        uiMsgKey = "status_cmd.iteration"
	msgStatusContextTokens    uiMsgKey = "status_cmd.context_tokens"
	msgStatusMessagesHistory  uiMsgKey = "status_cmd.messages_history"
	msgStatusActiveTools      uiMsgKey = "status_cmd.active_tools"
	msgCacheRatio             uiMsgKey = "cache.ratio"
	msgCacheNAInvalid         uiMsgKey = "cache.na_invalid"
	msgCacheNAReported        uiMsgKey = "cache.na_reported"
	msgCacheNA                uiMsgKey = "cache.na"
	msgMemStatusLine          uiMsgKey = "mem.status_line"
	msgMemLimitUnset          uiMsgKey = "mem.limit_unset"
	msgMemSourceDefault       uiMsgKey = "mem.source_default"
	msgProjDisabledConfig     uiMsgKey = "proj.disabled_config"
	msgProjDisabledEnv        uiMsgKey = "proj.disabled_env"
	msgProjRejected           uiMsgKey = "proj.rejected"
	msgProjNone               uiMsgKey = "proj.none"
	msgProjError              uiMsgKey = "proj.error"
	msgProjRulesBytes         uiMsgKey = "proj.rules_bytes"
	msgProjLoaded             uiMsgKey = "proj.loaded"
	msgProjIndexed            uiMsgKey = "proj.indexed"
	msgProjIncomplete         uiMsgKey = "proj.incomplete"
	msgProjSkippedWithReason  uiMsgKey = "proj.skipped_reason"
	msgProjSkipped            uiMsgKey = "proj.skipped"
	msgProjSkillsUnavailable  uiMsgKey = "proj.skills_unavailable"
	msgToolsNone              uiMsgKey = "tools_cmd.none"
	msgToolsTitle             uiMsgKey = "tools_cmd.title"
	msgToolsApprovalRequired  uiMsgKey = "tools_cmd.approval_required"
	msgToolsManualApproval    uiMsgKey = "tools_cmd.manual_approval"
	msgToolsHostGated         uiMsgKey = "tools_cmd.host_gated"
	msgToolsReadOnly          uiMsgKey = "tools_cmd.read_only"
	msgToolsREAActive         uiMsgKey = "tools_cmd.rea_active"

	// /clear, /copy, /auto, /compact, startup & local notices
	msgSessionCleared          uiMsgKey = "clear.divider"
	msgSessionClearedASCII     uiMsgKey = "clear.divider.ascii"
	msgClearRulesRemain        uiMsgKey = "clear.rules_remain"
	msgOperationCancelled      uiMsgKey = "local.operation_cancelled"
	msgWarnAutoAllStartup      uiMsgKey = "local.warn_auto_all_startup"
	msgProjectRulesConfigError uiMsgKey = "local.project_rules_config_error"
	msgProjectRulesLoaded      uiMsgKey = "local.project_rules_loaded"
	msgProjectRulesRejected    uiMsgKey = "local.project_rules_rejected"
	msgProjectCommandsError    uiMsgKey = "local.project_commands_error"
	msgProjectCommandsInc      uiMsgKey = "local.project_commands_incomplete"
	msgProjectRulesOmitted     uiMsgKey = "local.project_rules_omitted"
	msgProjectCmdError         uiMsgKey = "local.project_cmd_error"
	msgProjectCmdNotice        uiMsgKey = "local.project_cmd_notice"
	msgAutoUsage               uiMsgKey = "auto.usage"
	msgAutoReadOnlyNote        uiMsgKey = "auto.readonly_note"
	msgAutoManualAlwaysNote    uiMsgKey = "auto.manual_always_note"
	msgAutoBatchFrozenNote     uiMsgKey = "auto.batch_frozen_note"
	msgAutoAllActiveWarn       uiMsgKey = "auto.all_active_warn"
	msgAutoError               uiMsgKey = "auto.error"
	msgAutoCannotChangePending uiMsgKey = "auto.cannot_change_pending"
	msgAutoConfirmPrompt       uiMsgKey = "auto.confirm_prompt"
	msgAutoSetTo               uiMsgKey = "auto.set_to"
	msgAutoAllSetWarning       uiMsgKey = "auto.all_set_warning"
	msgAutoCancelledNotice     uiMsgKey = "auto.cancelled_notice"
	msgCompactBusy             uiMsgKey = "compact.busy"
	msgCompactResult           uiMsgKey = "compact.result"
	msgCopyUsage               uiMsgKey = "copy.usage"
	msgCopyNothing             uiMsgKey = "copy.nothing"
	msgCopyNoCode              uiMsgKey = "copy.no_code"
	msgCopyNoTool              uiMsgKey = "copy.no_tool"
	msgCopyTooLarge            uiMsgKey = "copy.too_large"
	msgCopyTargetReply         uiMsgKey = "copy.target.reply"
	msgCopyTargetCode          uiMsgKey = "copy.target.code"
	msgCopyTargetTool          uiMsgKey = "copy.target.tool"
	msgCopyOSC52               uiMsgKey = "copy.osc52"
	msgCopyRemoteSSH           uiMsgKey = "copy.remote_ssh"
	msgCopyLocal               uiMsgKey = "copy.local"
	msgCopyErrPrefix           uiMsgKey = "copy.err_prefix"
	msgCopySecretAdvisory      uiMsgKey = "copy.secret_advisory"

	// /memory & /remember
	msgMemBusySave          uiMsgKey = "mem.busy_save"
	msgMemBusyAccess        uiMsgKey = "mem.busy_access"
	msgMemNoRegistry        uiMsgKey = "mem.no_registry"
	msgMemRememberUsage     uiMsgKey = "mem.remember_usage"
	msgMemRejected          uiMsgKey = "mem.rejected"
	msgMemSavedWithWarn     uiMsgKey = "mem.saved_with_warn"
	msgMemSaveFailed        uiMsgKey = "mem.save_failed"
	msgMemSaved             uiMsgKey = "mem.saved"
	msgMemFsyncNote         uiMsgKey = "mem.fsync_note"
	msgMemError             uiMsgKey = "mem.error"
	msgMemSearchUsage       uiMsgKey = "mem.search_usage"
	msgMemSearchFailed      uiMsgKey = "mem.search_failed"
	msgMemDeleteUsage       uiMsgKey = "mem.delete_usage"
	msgMemDeleteError       uiMsgKey = "mem.delete_error"
	msgMemDeleteConfirm     uiMsgKey = "mem.delete_confirm"
	msgMemUsage             uiMsgKey = "mem.usage"
	msgMemDeleteNoReg       uiMsgKey = "mem.delete_no_reg"
	msgMemDeletedWithWarn   uiMsgKey = "mem.deleted_with_warn"
	msgMemDeleteFailed      uiMsgKey = "mem.delete_failed"
	msgMemDeleted           uiMsgKey = "mem.deleted"
	msgMemDeleteCancelled   uiMsgKey = "mem.delete_cancelled"
	msgMemListEmpty         uiMsgKey = "mem.list_empty"
	msgMemListHeader        uiMsgKey = "mem.list_header"
	msgMemListTags          uiMsgKey = "mem.list_tags"
	msgMemListCommands      uiMsgKey = "mem.list_commands"
	msgMemSearchEmpty       uiMsgKey = "mem.search_empty"
	msgMemSearchHeaderTrunc uiMsgKey = "mem.search_header_trunc"
	msgMemSearchHeader      uiMsgKey = "mem.search_header"

	// /skills & /skill
	msgSkillsUsage          uiMsgKey = "skills.usage"
	msgSkillUsage           uiMsgKey = "skill.usage"
	msgSkillsConfigError    uiMsgKey = "skills.config_error"
	msgSkillsDisabled       uiMsgKey = "skills.disabled"
	msgSkillsUnavailable    uiMsgKey = "skills.unavailable"
	msgSkillsError          uiMsgKey = "skills.error"
	msgSkillsNoneNotes      uiMsgKey = "skills.none_notes"
	msgSkillsNone           uiMsgKey = "skills.none"
	msgSkillsHeaderLong     uiMsgKey = "skills.header_long"
	msgSkillsHeaderShort    uiMsgKey = "skills.header_short"
	msgSkillsUseHint        uiMsgKey = "skills.use_hint"
	msgSkillsNoteLine       uiMsgKey = "skills.note_line"
	msgSkillsLimitReached   uiMsgKey = "skills.limit_reached"
	msgSkillsScanIncomplete uiMsgKey = "skills.scan_incomplete"
	msgSkillsSkippedNote    uiMsgKey = "skills.skipped_note"
	msgSkillInvalidName     uiMsgKey = "skill.invalid_name"
	msgSkillError           uiMsgKey = "skill.error"
	msgSkillLoadedNotice    uiMsgKey = "skill.loaded_notice"

	// Security gate prompts & advisory alert header (surrounding text only)
	msgApprovalPrompt         uiMsgKey = "gate.approval.prompt"
	msgApprovalOverflowHeader uiMsgKey = "gate.approval.overflow_header"
	msgApprovalOverflowNotice uiMsgKey = "gate.approval.overflow_notice"
	msgDisclosureAlertHeader  uiMsgKey = "gate.disclosure.alert_header"
	msgDisclosurePrompt       uiMsgKey = "gate.disclosure.prompt"
)

var uiCatalog = map[uiLang]map[uiMsgKey]string{
	langEN: {
		msgPlaceholderInput:     "Message to NabdCoder... (Ctrl+C to quit)",
		msgPlaceholderArea:      "Message to NabdCoder... (Enter to send, Alt+Enter for newline, Ctrl+C to quit)",
		msgPlaceholderAreaShort: "Message to NabdCoder...",

		msgWelcomeSandboxOn:        "Sandbox: Proven",
		msgWelcomeSandboxOff:       "Sandbox: Off",
		msgWelcomeSandboxOnShort:   "SB: Proven",
		msgWelcomeSandboxOffShort:  "SB: Off",
		msgWelcomeWideHint:         "Type / for commands · /status · /auto · /help",
		msgWelcomeWideHintASCII:    "Type / for commands | /status | /auto | /help",
		msgWelcomeCompactHint:      "Type / · /status · /auto · /help",
		msgWelcomeCompactHintASCII: "Type / | /status | /auto | /help",
		msgHeaderAutoReadOnly:      "Auto: ReadOnly",
		msgHeaderAutoAll:           "Auto: ALL",
		msgHeaderIter:              "Iter %d/%d",

		msgStatusReady:               "Ready",
		msgStatusThinking:            "Thinking...",
		msgStatusStreaming:           "Receiving reply... %d chars",
		msgStreamFallbackNotice:      "The provider rejected streaming. This reply used the non-streaming mode, and streaming is turned off for the rest of this session.",
		msgStreamPartial:             "Partial reply (the stream was interrupted; this text was not saved to the model context):\n%s",
		msgStatusAnalyzing:           "Analyzing results...",
		msgStatusError:               "Error",
		msgStatusCancelled:           "Cancelled by user",
		msgStatusExecuting:           "Executing: %s",
		msgStatusRunning:             "Running: %s",
		msgStatusApprovalRequired:    "Approval required [y/n]",
		msgStatusReviewDisclosure:    "Review tool output; scroll to end, then approve [y/n]",
		msgStatusScrollToEndBeforeY:  "Scroll to the end before approving disclosure",
		msgStatusIterationLimit:      "Iteration limit",
		msgStatusBlockedRepeat:       "Blocked repeated tool call",
		msgStatusNoToolToExpand:      "No tool output to expand",
		msgStatusAutoApproval:        "Auto-approval: %s",
		msgStatusAutoUnchanged:       "Auto-approval unchanged",
		msgStatusConfirmAutoAll:      "Confirm /auto all [y/N]",
		msgStatusCopying:             "Copying to clipboard...",
		msgStatusClipboardError:      "Clipboard error",
		msgStatusSavedMemoryWarn:     "Saved memory %s (with warning)",
		msgStatusMemorySaveRejected:  "Memory save rejected",
		msgStatusSavedMemory:         "Saved memory %s",
		msgStatusConfirmMemoryDelete: "Confirm memory delete [y/N]",
		msgStatusMemoryError:         "Memory error",
		msgStatusDeletedMemoryWarn:   "Deleted %s (with warning)",
		msgStatusMemoryDeleteFailed:  "Memory delete failed",
		msgStatusDeletedMemory:       "Deleted memory %s",
		msgStatusMemoryDeleteCancel:  "Memory delete cancelled",

		msgWorkedSec:             "Worked for %ds",
		msgWorkedMinSec:          "Worked for %dm %ds",
		msgWorkedHourMinSec:      "Worked for %dh %dm %ds",
		msgFooterDiscBottomFull:  "At Bottom %s (Press Y to send / N to reject)",
		msgFooterDiscBottomShort: "At Bottom %s (Y send / N reject)",
		msgFooterDiscScrollFull:  "Scroll: %d%% (Scroll to end before Y)",
		msgFooterDiscScrollShort: "Scroll: %d%% (Scroll to end)",
		msgFooterApprovalHint:    "Y approve%sN reject",
		msgFooterHintFull:        "Enter send%sAlt+Enter newline%sEsc cancel%sCtrl+O tool%s/help",
		msgFooterHintExpand:      "Enter send%sCtrl+O expand%s/help",
		msgFooterHintCancel:      "Enter send%sEsc cancel%s/help",
		msgFooterHintBasic:       "Enter send%s/help",
		msgFooterHintMinimal:     "Enter%s/help",

		msgSlashDescStatus:     "Show model, endpoint, sandbox, context usage, and REA status",
		msgSlashDescTools:      "List registered tools and approval requirements",
		msgSlashDescAuto:       "Auto-approval mode; 'all' needs an explicit y (/auto off|readonly|all)",
		msgSlashDescClear:      "Clear conversation history (keeps the active system prompt)",
		msgSlashDescCopy:       "Copy last reply (/copy code | /copy tool)",
		msgSlashDescCompact:    "Compact old tool outputs to free memory",
		msgSlashDescHelp:       "Show available commands and keyboard shortcuts",
		msgSlashDescSkills:     "List discovered project skills (.agents/skills)",
		msgSlashDescSkill:      "Load a project skill on demand (/skill <name> [args])",
		msgSlashDescRemember:   "Save a workspace memory (/remember [kind:] <text>)",
		msgSlashDescMemory:     "List, search, or delete workspace memories (/memory [search <q> | delete <id>])",
		msgSlashDescBrowse:     "List browser sessions; a human lifts UNKNOWN_OUTCOME (/browse unknown <session_id> [note])",
		msgSlashProjectPrefix:  "[project] ",
		msgSlashHintWide:       "↑/↓ select · Tab complete · Enter run · Esc close",
		msgSlashHintWideASCII:  "Up/Down select · Tab complete · Enter run · Esc close",
		msgSlashHintShort:      "↑↓ · Tab · Enter · Esc",
		msgSlashHintShortASCII: "Up/Down · Tab · Enter · Esc",

		msgHelpTitle:               "=== NabdCoder Help ===",
		msgHelpCommandsHeader:      "Commands:",
		msgHelpUndoDesc:            "Restore file from shadow backup",
		msgHelpExitDesc:            "Exit NabdCoder",
		msgHelpAutoHeader:          "Auto-approval (NABD_AUTO_APPROVE or /auto):",
		msgHelpAutoOffDesc:         "  off      - every tool approval and disclosure needs a manual decision (default)",
		msgHelpAutoReadOnlyDesc:    "  readonly - read-only tool output is disclosed automatically unless the advisory secret heuristic matches; that heuristic is not a guarantee",
		msgHelpAutoAllDesc:         "  all      - needs an explicit y to enable; bypasses approvals and disclosure review, except go_verify, mcp_call, browser_start, web_search, web_fetch, and memory_save which always need a manual approval",
		msgHelpAutoBatchNote:       "  A mode change never authorizes tool calls that were already requested.",
		msgHelpProjectCmdsDisabled: "Project Commands: disabled via %s=1",
		msgHelpProjectSkillsDis:    "Project Skills: disabled via %s=1",
		msgHelpProjectCmdsHeader:   "Project Commands (.nabd/commands/*.md):",
		msgHelpProjectSkillsLine:   "Project Skills (.agents/skills/<name>/SKILL.md): %d indexed (use /skills to list, /skill <name> [args] to load)",
		msgHelpKeybindingsHeader:   "Keybindings:",
		msgHelpKeyEnter:            "  Enter           - Send prompt to model",
		msgHelpKeyAltEnter:         "  Alt+Enter/Ctrl+J- Insert newline in multi-line prompt",
		msgHelpKeyUpDown:           "  Up / Down       - Navigate prompt history (at line 0)",
		msgHelpKeyEsc:              "  Esc             - Cancel active request (or reject approval/disclosure)",
		msgHelpKeyCtrlO:            "  Ctrl+O          - Toggle last tool output full view / summary",
		msgHelpKeyCtrlC:            "  Ctrl+C          - Force quit",

		msgStatusTitle:            "=== NabdCoder Status ===",
		msgStatusAutoApprove:      "Auto-approve: %s",
		msgStatusShadowFailing:    "Shadow cleanup: FAILING (%d consecutive) at %s: %s",
		msgStatusShadowOK:         "Shadow cleanup: ok (%s)",
		msgStatusShadowDurability: "Shadow durability: directory sync unsupported on this platform; the newest backup may not survive a sudden power loss (see docs/THREAT_MODEL.md)",
		msgStatusProvider:         "Provider: %s",
		msgStatusSearchGrounding:  "Search Grounding: %s",
		msgStatusOn:               "on",
		msgStatusOff:              "off",
		msgStatusModel:            "Model: %s",
		msgStatusDestination:      "Destination: %s",
		msgStatusAPIKey:           "API Key: %s",
		msgStatusKeyNone:          "none",
		msgStatusSandbox:          "Sandbox: %s",
		msgStatusSandboxProven:    "Proven (active execution restrictions)",
		msgStatusSandboxDisabled:  "Disabled",
		msgStatusREAEnabled:       "REA Reverse Engineering: Enabled (bin: %s, target: %s)",
		msgStatusREADisabled:      "REA Reverse Engineering: Disabled (opt-in via NABD_REA_MCP_BIN)",
		msgStatusWebSearch:        "Web Search: %s",
		msgStatusDisabled:         "disabled",
		msgStatusProjectRules:     "Project Rules: %s",
		msgStatusProjectCommands:  "Project Commands: %s",
		msgStatusProjectSkills:    "Project Skills: %s",
		msgStatusIteration:        "Iteration: %d / %d",
		msgStatusContextTokens:    "Context tokens: ~%d / %d (~%.1f%%)",
		msgStatusMessagesHistory:  "Messages in history: %d",
		msgStatusActiveTools:      "Active tools (%d): %s",
		msgCacheRatio:             "Cache: %.0f%% %s/%s (%d/%d)",
		msgCacheNAInvalid:         "Cache: n/a (%d invalid)",
		msgCacheNAReported:        "Cache: n/a (0/%d)",
		msgCacheNA:                "Cache: n/a",
		msgMemStatusLine:          "Memory: HeapAlloc: %.1f MiB | Go soft limit: %s (%s)",
		msgMemLimitUnset:          "unset",
		msgMemSourceDefault:       "default",
		msgProjDisabledConfig:     "disabled (%s)",
		msgProjDisabledEnv:        "disabled via %s=1",
		msgProjRejected:           "rejected (%s)",
		msgProjNone:               "none",
		msgProjError:              "error (%s)",
		msgProjRulesBytes:         "%s (%d bytes)",
		msgProjLoaded:             "%d loaded",
		msgProjIndexed:            "%d indexed",
		msgProjIncomplete:         "incomplete scan",
		msgProjSkippedWithReason:  "%d skipped (%s)",
		msgProjSkipped:            "%d skipped",
		msgProjSkillsUnavailable:  "unavailable (atomic no-follow unsupported on this platform)",
		msgToolsNone:              "No tools registered.",
		msgToolsTitle:             "=== Registered Tools ===",
		msgToolsApprovalRequired:  "approval required",
		msgToolsManualApproval:    "manual approval required (always prompted)",
		msgToolsHostGated:         "host-gated approval (out-of-band confirmation)",
		msgToolsReadOnly:          "read-only (no approval)",
		msgToolsREAActive:         "• REA Reverse Engineering tools are active via mcp_call(command: \"rea\", tool: \"<name>\")",

		msgSessionCleared:          "─── Session cleared ───",
		msgSessionClearedASCII:     "--- Session cleared ---",
		msgClearRulesRemain:        "Conversation cleared. Active project rules remain: %s (%d bytes, lower priority, untrusted repo content).",
		msgOperationCancelled:      "Operation cancelled.",
		msgWarnAutoAllStartup:      "⚠️ WARNING: Auto-approve mode is ALL. Set by %s. Tool execution approvals and output disclosures will be approved automatically for this session. Tool output and potential credentials may be sent to the model provider without manual review. Protected tools (%s) still require manual human approval on every call.",
		msgProjectRulesConfigError: "Project rules configuration error (failing closed): %s",
		msgProjectRulesLoaded:      "Loaded project rules from %s (%d bytes, lower priority, untrusted repo content). Use /status for details or %s=1 to disable.",
		msgProjectRulesRejected:    "Project rules rejected: %s",
		msgProjectCommandsError:    "Project commands scan error: %s",
		msgProjectCommandsInc:      "Project commands scan incomplete (%d loaded; directory/limit reached). See /status.",
		msgProjectRulesOmitted:     "Project rules (%s) omitted for this request: exceeds remaining context budget.",
		msgProjectCmdError:         "Project command error: %s",
		msgProjectCmdNotice:        "Project command /%s (source: %s; untrusted repository template)",
		msgAutoUsage:               "Auto-approval mode: %s\nUsage: /auto off | readonly | all",
		msgAutoReadOnlyNote:        "readonly: output of read-only tools is disclosed automatically whenever the advisory secret heuristic finds nothing. That heuristic is not comprehensive, so a clean result does not prove the output has no secrets.",
		msgAutoManualAlwaysNote:    "Always manually approved in every mode including all: %s.",
		msgAutoBatchFrozenNote:     "Changing mode never authorizes tool calls that were already requested: a batch keeps the mode it was queued under.",
		msgAutoAllActiveWarn:       "⚠️ WARNING: In 'all' mode, tool approvals and disclosures are bypassed. Tool outputs and potential credentials may be sent to the model provider.",
		msgAutoError:               "Error: %v",
		msgAutoCannotChangePending: "Cannot change auto-approval mode while a tool approval or disclosure is pending. Please approve or reject the pending action first.",
		msgAutoConfirmPrompt:       "Enable auto-approval ALL for this session? This bypasses tool execution approvals (except %s) and output disclosure review.\nPress y to enable; Esc, Enter or any other key cancels and keeps the current mode.",
		msgAutoSetTo:               "Auto-approval mode set to: %s",
		msgAutoAllSetWarning:       "Auto-approval mode set to: %s\n⚠️ WARNING: Tool execution approvals and output disclosures will be approved automatically for this session. Tool output and potential credentials may be sent to the model provider without manual review. Protected tools (%s) still require manual human approval on every call.",
		msgAutoCancelledNotice:     "Auto-approval request cancelled; mode remains %s.",
		msgCompactBusy:             "Cannot compact while an operation or approval is in progress.",
		msgCompactResult:           "Compacted %d tool outputs (~%s reduced in session buffer). HeapAlloc: %.1f MiB.",
		msgCopyUsage:               "Usage: /copy, /copy code, or /copy tool",
		msgCopyNothing:             "Nothing to copy yet.",
		msgCopyNoCode:              "No code block found in last reply.",
		msgCopyNoTool:              "No tool output to copy.",
		msgCopyTooLarge:            "Text exceeds clipboard limit (256 KiB)",
		msgCopyTargetReply:         "last reply",
		msgCopyTargetCode:          "code block",
		msgCopyTargetTool:          "tool output",
		msgCopyOSC52:               "Clipboard request for %s sent via OSC 52 (%d bytes); terminal acceptance not confirmed",
		msgCopyRemoteSSH:           "Copied %s (%d bytes via %s [remote SSH])",
		msgCopyLocal:               "Copied %s (%d bytes via %s)",
		msgCopyErrPrefix:           "Clipboard error: %s",
		msgCopySecretAdvisory:      "⚠️ Advisory: copied text resembles a credential (heuristic only); verify before pasting into untrusted targets.",

		msgMemBusySave:          "Cannot save memory while an operation or approval is in progress.",
		msgMemBusyAccess:        "Cannot access memory while an operation or approval is in progress.",
		msgMemNoRegistry:        "Memory error: tool registry is unavailable.",
		msgMemRememberUsage:     "Usage: %s",
		msgMemRejected:          "Memory rejected: %s",
		msgMemSavedWithWarn:     "Saved memory %s [%s]; warning: %s",
		msgMemSaveFailed:        "Memory save failed: %s",
		msgMemSaved:             "Saved memory %s [%s]",
		msgMemFsyncNote:         " (note: directory fsync is unsupported on this platform; see docs/THREAT_MODEL.md)",
		msgMemError:             "Memory error: %s",
		msgMemSearchUsage:       "Usage: /memory search <query>",
		msgMemSearchFailed:      "Memory search failed: %s",
		msgMemDeleteUsage:       "Usage: /memory delete <id>",
		msgMemDeleteError:       "Memory delete error: %s",
		msgMemDeleteConfirm:     "Delete memory %s [%s]: %s?\nPress y to delete; Esc, Enter or any other key cancels.",
		msgMemUsage:             "Usage: /memory | /memory search <query> | /memory delete <id>",
		msgMemDeleteNoReg:       "Memory delete failed: registry unavailable.",
		msgMemDeletedWithWarn:   "Deleted memory %s [%s]; warning: %s",
		msgMemDeleteFailed:      "Memory delete failed: %s",
		msgMemDeleted:           "Deleted memory %s [%s]",
		msgMemDeleteCancelled:   "Memory delete cancelled for %s.",
		msgMemListEmpty:         "No workspace memories saved yet. Use /remember [kind:] <text>.",
		msgMemListHeader:        "Workspace Memories (showing %d of %d):",
		msgMemListTags:          "    tags: %s",
		msgMemListCommands:      "Commands: /memory search <q> | /memory delete <id>",
		msgMemSearchEmpty:       "No matching workspace memories found.",
		msgMemSearchHeaderTrunc: "Memory Search (%d of %d matches, truncated):",
		msgMemSearchHeader:      "Memory Search (%d of %d matches):",

		msgSkillsUsage:          "Usage: /skills (use /skill <name> [args] to load a skill)",
		msgSkillUsage:           "Usage: /skill <name> [args] (use /skills to list available skills)",
		msgSkillsConfigError:    "Project skills configuration error (failing closed): %s",
		msgSkillsDisabled:       "Project skills are disabled via %s=1.",
		msgSkillsUnavailable:    "Project skills are unavailable on this platform (atomic no-follow traversal unsupported).",
		msgSkillsError:          "Project skills error: %s",
		msgSkillsNoneNotes:      "No valid project skills loaded (%s).",
		msgSkillsNone:           "No project skills found in .agents/skills/<name>/SKILL.md.",
		msgSkillsHeaderLong:     "Project Skills (.agents/skills/<name>/SKILL.md):",
		msgSkillsHeaderShort:    "Project Skills (%d):",
		msgSkillsUseHint:        "Use /skill <name> [args]",
		msgSkillsNoteLine:       "Note: %s (uninspected entries are not counted).",
		msgSkillsLimitReached:   "limit %d reached",
		msgSkillsScanIncomplete: "scan incomplete",
		msgSkillsSkippedNote:    "%d skipped",
		msgSkillInvalidName:     "Project skill error: invalid skill name %q (must match ^[a-z0-9][a-z0-9-]{0,63}$)",
		msgSkillError:           "Project skill error: %s",
		msgSkillLoadedNotice:    "Loaded project skill /skill %s (source: %s, %d bytes, sha256:%s; untrusted repository content)",

		msgApprovalPrompt:         "Approve %s? [Y/N]",
		msgApprovalOverflowHeader: "Approval Preview (%s):",
		msgApprovalOverflowNotice: "(Full preview printed above; scroll up to review)",
		msgDisclosureAlertHeader:  "⚠️  ADVISORY WARNING: Potential credentials detected in tool output!",
		msgDisclosurePrompt:       "Send the displayed tool output to the model? [Y/N]",
	},
	langAR: {
		msgPlaceholderInput:     "اكتب رسالة إلى NabdCoder... (Ctrl+C للخروج)",
		msgPlaceholderArea:      "اكتب رسالة إلى NabdCoder... (Enter للإرسال، Alt+Enter لسطر جديد، Ctrl+C للخروج)",
		msgPlaceholderAreaShort: "اكتب رسالة إلى NabdCoder...",

		msgWelcomeSandboxOn:        "العزل: مفعّل",
		msgWelcomeSandboxOff:       "العزل: معطّل",
		msgWelcomeSandboxOnShort:   "عزل: مفعّل",
		msgWelcomeSandboxOffShort:  "عزل: معطّل",
		msgWelcomeWideHint:         "اكتب / للأوامر · /status · /auto · /help",
		msgWelcomeWideHintASCII:    "اكتب / للأوامر | /status | /auto | /help",
		msgWelcomeCompactHint:      "اكتب / · /status · /auto · /help",
		msgWelcomeCompactHintASCII: "اكتب / | /status | /auto | /help",
		msgHeaderAutoReadOnly:      "تلقائي: قراءة فقط",
		msgHeaderAutoAll:           "تلقائي: الكل",
		msgHeaderIter:              "دورة %d/%d",

		msgStatusReady:               "جاهز",
		msgStatusThinking:            "يفكّر...",
		msgStatusStreaming:           "يستقبل الرد... %d حرفاً",
		msgStreamFallbackNotice:      "رفض المزوّد البث. استُخدم الوضع غير المتدفق لهذا الرد، وتم إيقاف البث لبقية هذه الجلسة.",
		msgStreamPartial:             "رد جزئي (انقطع البث؛ لم يُحفظ هذا النص في سياق النموذج):\n%s",
		msgStatusAnalyzing:           "يحلّل النتائج...",
		msgStatusError:               "خطأ",
		msgStatusCancelled:           "ألغاه المستخدم",
		msgStatusExecuting:           "تنفيذ: %s",
		msgStatusRunning:             "تشغيل: %s",
		msgStatusApprovalRequired:    "تأكيد مطلوب [y/n]",
		msgStatusReviewDisclosure:    "راجع ناتج الأداة؛ مرّر للنهاية ثم وافق [y/n]",
		msgStatusScrollToEndBeforeY:  "مرّر للنهاية قبل الموافقة على الإرسال",
		msgStatusIterationLimit:      "حد الدورات",
		msgStatusBlockedRepeat:       "تم حظر تكرار الأداة",
		msgStatusNoToolToExpand:      "لا يوجد ناتج أداة لتوسيعه",
		msgStatusAutoApproval:        "الموافقة التلقائية: %s",
		msgStatusAutoUnchanged:       "بقيت الموافقة التلقائية كما هي",
		msgStatusConfirmAutoAll:      "تأكيد /auto all [y/N]",
		msgStatusCopying:             "جارٍ النسخ إلى الحافظة...",
		msgStatusClipboardError:      "خطأ في الحافظة",
		msgStatusSavedMemoryWarn:     "حُفظت الذاكرة %s (مع تحذير)",
		msgStatusMemorySaveRejected:  "رُفض حفظ الذاكرة",
		msgStatusSavedMemory:         "تم حفظ الذاكرة %s",
		msgStatusConfirmMemoryDelete: "تأكيد حذف الذاكرة [y/N]",
		msgStatusMemoryError:         "خطأ في الذاكرة",
		msgStatusDeletedMemoryWarn:   "حُذفت %s (مع تحذير)",
		msgStatusMemoryDeleteFailed:  "فشل حذف الذاكرة",
		msgStatusDeletedMemory:       "تم حذف الذاكرة %s",
		msgStatusMemoryDeleteCancel:  "أُلغي حذف الذاكرة",

		msgWorkedSec:             "عمل لمدة %dث",
		msgWorkedMinSec:          "عمل لمدة %dد %dث",
		msgWorkedHourMinSec:      "عمل لمدة %dس %dد %dث",
		msgFooterDiscBottomFull:  "في النهاية %s (اضغط Y للإرسال / N للرفض)",
		msgFooterDiscBottomShort: "في النهاية %s (Y إرسال / N رفض)",
		msgFooterDiscScrollFull:  "التمرير: %d%% (مرّر للنهاية قبل Y)",
		msgFooterDiscScrollShort: "التمرير: %d%% (مرّر للنهاية)",
		msgFooterApprovalHint:    "Y موافقة%sN رفض",
		msgFooterHintFull:        "Enter إرسال%sAlt+Enter سطر%sEsc إلغاء%sCtrl+O توسيع%s/help",
		msgFooterHintExpand:      "Enter إرسال%sCtrl+O توسيع%s/help",
		msgFooterHintCancel:      "Enter إرسال%sEsc إلغاء%s/help",
		msgFooterHintBasic:       "Enter إرسال%s/help",
		msgFooterHintMinimal:     "Enter%s/help",

		msgSlashDescStatus:     "عرض النموذج والمزوّد والعزل واستخدام السياق وحالة REA",
		msgSlashDescTools:      "عرض الأدوات المسجّلة ومتطلبات الموافقة",
		msgSlashDescAuto:       "وضع الموافقة التلقائية؛ 'all' يتطلب y صريحاً (/auto off|readonly|all)",
		msgSlashDescClear:      "مسح سجل المحادثة (مع إبقاء موجه النظام النشط)",
		msgSlashDescCopy:       "نسخ آخر رد (/copy code | /copy tool)",
		msgSlashDescCompact:    "ضغط مخرجات الأدوات القديمة لتحرير الذاكرة",
		msgSlashDescHelp:       "عرض الأوامر المتاحة واختصارات لوحة المفاتيح",
		msgSlashDescSkills:     "عرض مهارات المشروع المكتشفة (.agents/skills)",
		msgSlashDescSkill:      "تحميل مهارة مشروع عند الطلب (/skill <name> [args])",
		msgSlashDescRemember:   "حفظ ذاكرة لمساحة العمل (/remember [kind:] <text>)",
		msgSlashDescMemory:     "عرض أو بحث أو حذف ذكريات مساحة العمل (/memory [search <q> | delete <id>])",
		msgSlashDescBrowse:     "عرض جلسات التصفح؛ يرفع الإنسان قفل UNKNOWN_OUTCOME (/browse unknown <session_id> [note])",
		msgSlashProjectPrefix:  "[مشروع] ",
		msgSlashHintWide:       "↑/↓ اختيار · Tab إكمال · Enter تنفيذ · Esc إغلاق",
		msgSlashHintWideASCII:  "Up/Down اختيار | Tab إكمال | Enter تنفيذ | Esc إغلاق",
		msgSlashHintShort:      "↑↓ · Tab · Enter · Esc",
		msgSlashHintShortASCII: "Up/Down | Tab | Enter | Esc",

		msgHelpTitle:               "=== مساعدة NabdCoder ===",
		msgHelpCommandsHeader:      "الأوامر:",
		msgHelpUndoDesc:            "استعادة ملف من نسخة Shadow الاحتياطية",
		msgHelpExitDesc:            "الخروج من NabdCoder",
		msgHelpAutoHeader:          "الموافقة التلقائية (NABD_AUTO_APPROVE أو /auto):",
		msgHelpAutoOffDesc:         "  off      - كل موافقة أداة وإفشاء ناتج يتطلب قراراً يدوياً (الافتراضي)",
		msgHelpAutoReadOnlyDesc:    "  readonly - يُفشى ناتج أدوات القراءة فقط تلقائياً ما لم ينطبق كشف الأسرار الإرشادي؛ وهذا الكشف ليس ضماناً",
		msgHelpAutoAllDesc:         "  all      - يتطلب y صريحاً للتفعيل؛ يتجاوز الموافقات ومراجعة الإفشاء باستثناء go_verify وmcp_call وbrowser_start وweb_search وweb_fetch وmemory_save التي تتطلب دائماً موافقة يدوية",
		msgHelpAutoBatchNote:       "  تغيير الوضع لا يجيز أبداً استدعاءات أدوات طُلبت مسبقاً.",
		msgHelpProjectCmdsDisabled: "أوامر المشروع: معطّلة عبر %s=1",
		msgHelpProjectSkillsDis:    "مهارات المشروع: معطّلة عبر %s=1",
		msgHelpProjectCmdsHeader:   "أوامر المشروع (.nabd/commands/*.md):",
		msgHelpProjectSkillsLine:   "مهارات المشروع (.agents/skills/<name>/SKILL.md): %d مفهرسة (استخدم /skills للعرض، و/skill <name> [args] للتحميل)",
		msgHelpKeybindingsHeader:   "اختصارات لوحة المفاتيح:",
		msgHelpKeyEnter:            "  Enter           - إرسال الرسالة إلى النموذج",
		msgHelpKeyAltEnter:         "  Alt+Enter/Ctrl+J- إدراج سطر جديد في الإدخال متعدد الأسطر",
		msgHelpKeyUpDown:           "  Up / Down       - التنقل في سجل الأوامر (عند السطر 0)",
		msgHelpKeyEsc:              "  Esc             - إلغاء الطلب النشط (أو رفض الموافقة/الإفشاء)",
		msgHelpKeyCtrlO:            "  Ctrl+O          - تبديل العرض الكامل / المختصر لآخر ناتج أداة",
		msgHelpKeyCtrlC:            "  Ctrl+C          - إغلاق فوري",

		msgStatusTitle:            "=== حالة NabdCoder ===",
		msgStatusAutoApprove:      "الموافقة التلقائية: %s",
		msgStatusShadowFailing:    "تنظيف Shadow: فاشل (%d متتالية) عند %s: %s",
		msgStatusShadowOK:         "تنظيف Shadow: سليم (%s)",
		msgStatusShadowDurability: "متانة Shadow: مزامنة الدليل غير مدعومة على هذه المنصة؛ قد لا تنجو أحدث نسخة عند انقطاع الكهرباء (راجع docs/THREAT_MODEL.md)",
		msgStatusProvider:         "المزوّد: %s",
		msgStatusSearchGrounding:  "بحث Google: %s",
		msgStatusOn:               "مفعّل",
		msgStatusOff:              "معطّل",
		msgStatusModel:            "النموذج: %s",
		msgStatusDestination:      "الوجهة: %s",
		msgStatusAPIKey:           "مفتاح API: %s",
		msgStatusKeyNone:          "غير مضبوط",
		msgStatusSandbox:          "العزل (Sandbox): %s",
		msgStatusSandboxProven:    "مفعّل (قيود تنفيذ مثبّتة)",
		msgStatusSandboxDisabled:  "معطّل",
		msgStatusREAEnabled:       "الهندسة العكسية REA: مفعّلة (bin: %s، target: %s)",
		msgStatusREADisabled:      "الهندسة العكسية REA: معطّلة (تُفعَّل عبر NABD_REA_MCP_BIN)",
		msgStatusWebSearch:        "بحث الويب: %s",
		msgStatusDisabled:         "معطّل",
		msgStatusProjectRules:     "قواعد المشروع: %s",
		msgStatusProjectCommands:  "أوامر المشروع: %s",
		msgStatusProjectSkills:    "مهارات المشروع: %s",
		msgStatusIteration:        "الدورة: %d / %d",
		msgStatusContextTokens:    "رموز السياق: ~%d / %d (~%.1f%%)",
		msgStatusMessagesHistory:  "الرسائل في السجل: %d",
		msgStatusActiveTools:      "الأدوات النشطة (%d): %s",
		msgCacheRatio:             "الذاكرة المؤقتة (Cache): %.0f%% %s/%s (%d/%d)",
		msgCacheNAInvalid:         "الذاكرة المؤقتة (Cache): غير متاحة (%d غير صالحة)",
		msgCacheNAReported:        "الذاكرة المؤقتة (Cache): غير متاحة (0/%d)",
		msgCacheNA:                "الذاكرة المؤقتة (Cache): غير متاحة",
		msgMemStatusLine:          "الذاكرة: HeapAlloc: %.1f MiB | حد Go المرن: %s (%s)",
		msgMemLimitUnset:          "غير مضبوط",
		msgMemSourceDefault:       "افتراضي",
		msgProjDisabledConfig:     "معطّل (%s)",
		msgProjDisabledEnv:        "معطّل عبر %s=1",
		msgProjRejected:           "مرفوض (%s)",
		msgProjNone:               "لا يوجد",
		msgProjError:              "خطأ (%s)",
		msgProjRulesBytes:         "%s (%d بايت)",
		msgProjLoaded:             "%d محمّل",
		msgProjIndexed:            "%d مفهرسة",
		msgProjIncomplete:         "مسح غير مكتمل",
		msgProjSkippedWithReason:  "%d متجاهَل (%s)",
		msgProjSkipped:            "%d متجاهَل",
		msgProjSkillsUnavailable:  "غير متاحة (الفتح الذري بدون تتبع روابط غير مدعوم على هذه المنصة)",
		msgToolsNone:              "لا توجد أدوات مسجّلة.",
		msgToolsTitle:             "=== الأدوات المسجّلة ===",
		msgToolsApprovalRequired:  "يتطلب موافقة",
		msgToolsManualApproval:    "يتطلب موافقة يدوية إلزامية (تُطلب كل مرة)",
		msgToolsHostGated:         "موافقة بوابة المضيف (تأكيد خارجي إلزامي)",
		msgToolsReadOnly:          "للقراءة فقط (دون موافقة)",
		msgToolsREAActive:         "• أدوات الهندسة العكسية REA نشطة عبر mcp_call(command: \"rea\", tool: \"<name>\")",

		msgSessionCleared:          "─── تم مسح الجلسة ───",
		msgSessionClearedASCII:     "--- تم مسح الجلسة ---",
		msgClearRulesRemain:        "تم مسح المحادثة. تبقى قواعد المشروع النشطة: %s (%d بايت، أولوية أدنى، محتوى مستودع غير موثوق).",
		msgOperationCancelled:      "تم إلغاء العملية.",
		msgWarnAutoAllStartup:      "⚠️ تحذير: وضع الموافقة التلقائية هو ALL (مضبوط عبر %s). ستُعتمد موافقات تنفيذ الأدوات وإفشاء المخرجات تلقائياً لهذه الجلسة، وقد تُرسل مخرجات الأدوات وبيانات اعتماد محتملة إلى مزوّد النموذج دون مراجعة يدوية. تبقى الأدوات المحمية (%s) بحاجة لموافقة بشرية يدوية عند كل استدعاء.",
		msgProjectRulesConfigError: "خطأ إعداد قواعد المشروع (إغلاق آمن): %s",
		msgProjectRulesLoaded:      "تم تحميل قواعد المشروع من %s (%d بايت، أولوية أدنى، محتوى مستودع غير موثوق). استخدم /status للتفاصيل أو %s=1 للتعطيل.",
		msgProjectRulesRejected:    "تم رفض قواعد المشروع: %s",
		msgProjectCommandsError:    "خطأ فحص أوامر المشروع: %s",
		msgProjectCommandsInc:      "فحص أوامر المشروع غير مكتمل (تم تحميل %d؛ بلغ حد الدليل/العدد). راجع /status.",
		msgProjectRulesOmitted:     "استُثنيت قواعد المشروع (%s) لهذا الطلب: تتجاوز ميزانية السياق المتبقية.",
		msgProjectCmdError:         "خطأ أمر المشروع: %s",
		msgProjectCmdNotice:        "أمر المشروع /%s (المصدر: %s؛ قالب مستودع غير موثوق)",
		msgAutoUsage:               "وضع الموافقة التلقائية: %s\nالاستخدام: /auto off | readonly | all",
		msgAutoReadOnlyNote:        "readonly: يُفشى ناتج أدوات القراءة فقط تلقائياً عندما لا يجد الكشف الإرشادي للأسرار شيئاً. هذا الكشف غير شامل، لذا النتيجة النظيفة لا تثبت خلو الناتج من الأسرار.",
		msgAutoManualAlwaysNote:    "تتطلب موافقة يدوية دائماً في كل الأوضاع بما فيها all: %s.",
		msgAutoBatchFrozenNote:     "تغيير الوضع لا يجيز أبداً استدعاءات أدوات طُلبت مسبقاً: تحتفظ الدفعة بالوضع الذي أُدرجت تحته.",
		msgAutoAllActiveWarn:       "⚠️ تحذير: في وضع 'all' تُتجاوز موافقات الأدوات ومراجعة الإفشاء. قد تُرسل مخرجات الأدوات وبيانات اعتماد محتملة إلى مزوّد النموذج.",
		msgAutoError:               "خطأ: %v",
		msgAutoCannotChangePending: "لا يمكن تغيير وضع الموافقة التلقائية أثناء انتظار موافقة أداة أو إفشاء ناتج. يُرجى اعتماد الإجراء المعلّق أو رفضه أولاً.",
		msgAutoConfirmPrompt:       "هل تريد تفعيل الموافقة التلقائية ALL لهذه الجلسة؟ يتجاوز هذا موافقات تنفيذ الأدوات (باستثناء %s) ومراجعة إفشاء المخرجات.\nاضغط y للتفعيل؛ Esc أو Enter أو أي مفتاح آخر يلغي ويبقي الوضع الحالي.",
		msgAutoSetTo:               "تم ضبط وضع الموافقة التلقائية على: %s",
		msgAutoAllSetWarning:       "تم ضبط وضع الموافقة التلقائية على: %s\n⚠️ تحذير: ستُعتمد موافقات تنفيذ الأدوات وإفشاء المخرجات تلقائياً لهذه الجلسة، وقد تُرسل مخرجات الأدوات وبيانات اعتماد محتملة إلى مزوّد النموذج دون مراجعة يدوية. تبقى الأدوات المحمية (%s) بحاجة لموافقة بشرية يدوية عند كل استدعاء.",
		msgAutoCancelledNotice:     "أُلغي طلب الموافقة التلقائية؛ يبقى الوضع %s.",
		msgCompactBusy:             "لا يمكن الضغط أثناء تنفيذ عملية أو انتظار موافقة.",
		msgCompactResult:           "تم ضغط %d مخرجات أدوات (~%s تم تقليصها في مخزن الجلسة). HeapAlloc: %.1f MiB.",
		msgCopyUsage:               "الاستخدام: /copy أو /copy code أو /copy tool",
		msgCopyNothing:             "لا يوجد ما يُنسخ بعد.",
		msgCopyNoCode:              "لم يُعثر على كتلة كود في آخر رد.",
		msgCopyNoTool:              "لا يوجد ناتج أداة لنسخه.",
		msgCopyTooLarge:            "يتجاوز النص حد الحافظة (256 KiB)",
		msgCopyTargetReply:         "آخر رد",
		msgCopyTargetCode:          "كتلة الكود",
		msgCopyTargetTool:          "ناتج الأداة",
		msgCopyOSC52:               "أُرسل طلب نسخ %s عبر OSC 52 (%d بايت)؛ لم يتأكد قبول الطرفية",
		msgCopyRemoteSSH:           "تم نسخ %s (%d بايت عبر %s [SSH بعيد])",
		msgCopyLocal:               "تم نسخ %s (%d بايت عبر %s)",
		msgCopyErrPrefix:           "خطأ في الحافظة: %s",
		msgCopySecretAdvisory:      "⚠️ تنبيه إرشادي: النص المنسوخ يشبه بيانات اعتماد (كشف إرشادي فقط)؛ تحقّق قبل اللصق في وجهات غير موثوقة.",

		msgMemBusySave:          "لا يمكن حفظ الذاكرة أثناء تنفيذ عملية أو انتظار موافقة.",
		msgMemBusyAccess:        "لا يمكن الوصول إلى الذاكرة أثناء تنفيذ عملية أو انتظار موافقة.",
		msgMemNoRegistry:        "خطأ في الذاكرة: سجل الأدوات غير متاح.",
		msgMemRememberUsage:     "الاستخدام: %s",
		msgMemRejected:          "رُفضت الذاكرة: %s",
		msgMemSavedWithWarn:     "تم حفظ الذاكرة %s [%s]؛ تحذير: %s",
		msgMemSaveFailed:        "فشل حفظ الذاكرة: %s",
		msgMemSaved:             "تم حفظ الذاكرة %s [%s]",
		msgMemFsyncNote:         " (ملاحظة: مزامنة الدليل غير مدعومة على هذه المنصة؛ راجع docs/THREAT_MODEL.md)",
		msgMemError:             "خطأ في الذاكرة: %s",
		msgMemSearchUsage:       "الاستخدام: /memory search <query>",
		msgMemSearchFailed:      "فشل البحث في الذاكرة: %s",
		msgMemDeleteUsage:       "الاستخدام: /memory delete <id>",
		msgMemDeleteError:       "خطأ حذف الذاكرة: %s",
		msgMemDeleteConfirm:     "حذف الذاكرة %s [%s]: %s؟\nاضغط y للحذف؛ Esc أو Enter أو أي مفتاح آخر للإلغاء.",
		msgMemUsage:             "الاستخدام: /memory | /memory search <query> | /memory delete <id>",
		msgMemDeleteNoReg:       "فشل حذف الذاكرة: سجل الأدوات غير متاح.",
		msgMemDeletedWithWarn:   "تم حذف الذاكرة %s [%s]؛ تحذير: %s",
		msgMemDeleteFailed:      "فشل حذف الذاكرة: %s",
		msgMemDeleted:           "تم حذف الذاكرة %s [%s]",
		msgMemDeleteCancelled:   "أُلغي حذف الذاكرة %s.",
		msgMemListEmpty:         "لا توجد ذكريات محفوظة لمساحة العمل بعد. استخدم /remember [kind:] <text>.",
		msgMemListHeader:        "ذكريات مساحة العمل (عرض %d من %d):",
		msgMemListTags:          "    وسوم: %s",
		msgMemListCommands:      "الأوامر: /memory search <q> | /memory delete <id>",
		msgMemSearchEmpty:       "لم يُعثر على ذكريات مطابقة في مساحة العمل.",
		msgMemSearchHeaderTrunc: "نتائج البحث في الذاكرة (%d من %d تطابق، مقتطعة):",
		msgMemSearchHeader:      "نتائج البحث في الذاكرة (%d من %d تطابق):",

		msgSkillsUsage:          "الاستخدام: /skills (استخدم /skill <name> [args] لتحميل مهارة)",
		msgSkillUsage:           "الاستخدام: /skill <name> [args] (استخدم /skills لعرض المهارات المتاحة)",
		msgSkillsConfigError:    "خطأ إعداد مهارات المشروع (إغلاق آمن): %s",
		msgSkillsDisabled:       "مهارات المشروع معطّلة عبر %s=1.",
		msgSkillsUnavailable:    "مهارات المشروع غير متاحة على هذه المنصة (العبور الذري بدون تتبع روابط غير مدعوم).",
		msgSkillsError:          "خطأ مهارات المشروع: %s",
		msgSkillsNoneNotes:      "لم تُحمَّل مهارات مشروع صالحة (%s).",
		msgSkillsNone:           "لم يُعثر على مهارات مشروع في .agents/skills/<name>/SKILL.md.",
		msgSkillsHeaderLong:     "مهارات المشروع (.agents/skills/<name>/SKILL.md):",
		msgSkillsHeaderShort:    "مهارات المشروع (%d):",
		msgSkillsUseHint:        "استخدم /skill <name> [args]",
		msgSkillsNoteLine:       "ملاحظة: %s (العناصر غير المفحوصة غير محسوبة).",
		msgSkillsLimitReached:   "تم بلوغ الحد %d",
		msgSkillsScanIncomplete: "المسح غير مكتمل",
		msgSkillsSkippedNote:    "%d متجاهَل",
		msgSkillInvalidName:     "خطأ مهارة المشروع: اسم مهارة غير صالح %q (يجب أن يطابق ^[a-z0-9][a-z0-9-]{0,63}$)",
		msgSkillError:           "خطأ مهارة المشروع: %s",
		msgSkillLoadedNotice:    "تم تحميل مهارة المشروع /skill %s (المصدر: %s، %d بايت، sha256:%s؛ محتوى مستودع غير موثوق)",

		msgApprovalPrompt:         "الموافقة على %s؟ [Y/N]",
		msgApprovalOverflowHeader: "معاينة الموافقة (%s):",
		msgApprovalOverflowNotice: "(طُبعت المعاينة أعلاه؛ مرّر للأعلى)",
		msgDisclosureAlertHeader:  "⚠️  تنبيه إرشادي: احتمال وجود بيانات اعتماد في ناتج الأداة!",
		msgDisclosurePrompt:       "إرسال ناتج الأداة المعروض إلى النموذج؟ [Y/N]",
	},
}

var slashDescKeys = map[string]uiMsgKey{
	"status":   msgSlashDescStatus,
	"tools":    msgSlashDescTools,
	"auto":     msgSlashDescAuto,
	"clear":    msgSlashDescClear,
	"copy":     msgSlashDescCopy,
	"compact":  msgSlashDescCompact,
	"help":     msgSlashDescHelp,
	"skills":   msgSlashDescSkills,
	"skill":    msgSlashDescSkill,
	"remember": msgSlashDescRemember,
	"memory":   msgSlashDescMemory,
	"browse":   msgSlashDescBrowse,
}

func tr(lang uiLang, key uiMsgKey) string {
	if table, ok := uiCatalog[lang]; ok {
		if s, ok := table[key]; ok && s != "" {
			return s
		}
	}
	if s, ok := uiCatalog[langEN][key]; ok {
		return s
	}
	return string(key)
}

func trf(lang uiLang, key uiMsgKey, args ...any) string {
	return fmt.Sprintf(tr(lang, key), args...)
}

func (m *uiModel) activeLang() uiLang {
	if m == nil || m.lang == "" {
		return langEN
	}
	if _, ok := uiCatalog[m.lang]; !ok {
		return langEN
	}
	return m.lang
}

func (m *uiModel) t(key uiMsgKey) string {
	return tr(m.activeLang(), key)
}

func (m *uiModel) tf(key uiMsgKey, args ...any) string {
	return trf(m.activeLang(), key, args...)
}

func (m *uiModel) setLang(lang uiLang) {
	if _, ok := uiCatalog[lang]; !ok {
		lang = langEN
	}
	m.lang = lang
	m.palette.lang = lang
	if lang == langAR {
		// Keep bubbles/textarea Placeholder empty to prevent byte-slice UTF-8
		// corruption in bubbles@v0.18.0 placeholderView(); renderComposerInputView
		// draws the Arabic placeholder cleanly instead.
		m.textInput.Placeholder = ""
		m.textArea.Placeholder = ""
	} else {
		m.textInput.Placeholder = tr(langEN, msgPlaceholderInput)
		m.textArea.Placeholder = tr(langEN, msgPlaceholderArea)
	}
	m.refresh()
}

func slashCommandDescription(cmd slashCommand, lang uiLang) string {
	if cmd.IsProject || lang != langAR {
		return cmd.Description
	}
	if key, ok := slashDescKeys[cmd.Name]; ok {
		return tr(lang, key)
	}
	return cmd.Description
}

func isDisclosureScrollReminderStatus(status string) bool {
	return status == tr(langEN, msgStatusScrollToEndBeforeY) ||
		status == tr(langAR, msgStatusScrollToEndBeforeY)
}
