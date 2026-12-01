package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"telegram-group-mention-bot/internal/i18n"
	"telegram-group-mention-bot/internal/storage"

	t "github.com/mymmrac/telego"
)

// outcome is the result of a group action. Commands reply with it; callback buttons
// show it as a toast and edit the picker message.
type outcome struct {
	text   string // plain text, or ready MarkdownV2 when md is set
	md     bool
	ok     bool // the action changed something (as opposed to "already a member" etc.)
	silent bool // the action already posted its own message (mentions)
}

// render returns the MarkdownV2 text of the outcome.
func (o outcome) render() string {
	if o.md {
		return o.text
	}

	return escapeMarkdownV2(o.text)
}

func (b *Bot) joinGroup(ctx context.Context, group *storage.MentionGroup, user *t.User, chatID int64) outcome {
	lang := langOf(user)
	slog.Debug("bot: Joining group", "group_name", group.Name, "chat_id", chatID, "user_id", user.ID)

	// group_members references users, and the sync middleware only runs for group chats (not for a
	// private chat with the bot), so make sure the user row exists before joining
	if _, err := b.storage.CreateOrUpdateUser(ctx, user.ID, user.Username, user.FirstName, user.LastName); err != nil {
		logError("bot: Failed to sync user before joining", err, "chat_id", chatID, "user_id", user.ID)

		return outcome{text: tr(lang, "join.failed")}
	}

	// Idempotent insert
	added, err := b.storage.AddMember(ctx, group.ID, &storage.User{ID: user.ID})
	if err != nil {
		logError("bot: Failed to add user to group", err, "group_name", group.Name, "chat_id", chatID, "user_id", user.ID)

		return outcome{text: tr(lang, "join.failed")}
	}

	if !added {
		return outcome{text: tr(lang, "join.already", group.Name)}
	}

	slog.Info("bot: User joined group", "group_name", group.Name, "chat_id", chatID, "user_id", user.ID)

	return outcome{text: tr(lang, "join.done", group.Name), ok: true}
}

func (b *Bot) leaveGroup(ctx context.Context, group *storage.MentionGroup, user *t.User, chatID int64) outcome {
	lang, userID := langOf(user), user.ID
	slog.Debug("bot: Leaving group", "group_name", group.Name, "chat_id", chatID, "user_id", userID)

	removed, err := b.storage.RemoveMember(ctx, group.ID, userID)
	if err != nil {
		logError("bot: Failed to remove user from group", err, "group_name", group.Name, "chat_id", chatID, "user_id", userID)

		return outcome{text: tr(lang, "leave.failed")}
	}

	if !removed {
		return outcome{text: tr(lang, "leave.not_member", group.Name)}
	}

	slog.Info("bot: User left group", "group_name", group.Name, "chat_id", chatID, "user_id", userID)

	return outcome{text: tr(lang, "leave.done", group.Name), ok: true}
}

func (b *Bot) deleteGroup(ctx context.Context, lang i18n.Lang, group *storage.MentionGroup, chatID int64) outcome {
	slog.Debug("bot: Deleting group", "group_name", group.Name, "chat_id", chatID)

	if len(group.Members) > 0 {
		return outcome{text: tr(lang, "del.has_members")}
	}

	if err := b.storage.DeleteGroup(ctx, group.ID); err != nil {
		logError("bot: Failed to delete group", err, "group_name", group.Name, "chat_id", chatID)

		return outcome{text: tr(lang, "del.failed")}
	}

	slog.Info("bot: Group deleted", "group_name", group.Name, "chat_id", chatID)

	return outcome{text: tr(lang, "del.done", group.Name), ok: true}
}

// expandableMembersThreshold is the member count above which /show hides the list in an
// expandable blockquote.
const expandableMembersThreshold = 10

func (b *Bot) showGroupMembers(lang i18n.Lang, group *storage.MentionGroup) outcome {
	if len(group.Members) == 0 {
		return outcome{text: tr(lang, "show.empty", group.Name)}
	}

	header := md(lang, "show.header", group.Name, len(group.Members))
	memberList := b.formatMemberList(group.Members)

	if len(memberList) <= expandableMembersThreshold {
		return outcome{text: header + "\n" + escapeMarkdownV2(strings.Join(memberList, "\n")), md: true}
	}

	return outcome{text: header + "\n" + expandableBlockquote(memberList), md: true}
}

// expandableBlockquote renders lines as a MarkdownV2 expandable blockquote.
func expandableBlockquote(lines []string) string {
	var sb strings.Builder

	for i, line := range lines {
		if i == 0 {
			sb.WriteString("**>")
		} else {
			sb.WriteString("\n>")
		}

		sb.WriteString(escapeMarkdownV2(line))
	}

	sb.WriteString("||")

	return sb.String()
}

// anonymousAdminBotID is the user ID Telegram shows for messages sent by anonymous group admins.
const anonymousAdminBotID int64 = 1087968824

// mentionGroups posts one mention message for the groups on behalf of actor. originalMessage
// (may be nil) is the message the post replies to and whose forum topic it stays in; command (may
// be nil) is the command message to auto-delete together with a service notice (nil for free-form
// mentions, whose message is ordinary chat content); note is optional text from the command that is
// shown below the header.
// Cooldowns and the member cap apply here, so commands, buttons and free-form mentions share them.
func (b *Bot) mentionGroups(ctx context.Context, groups []storage.MentionGroup, chatID int64, originalMessage, command *t.Message, actor *t.User, note string) {
	slog.Debug("bot: Mentioning groups", "chat_id", chatID, "group_count", len(groups))

	lang := langOf(actor)

	var withMembers []storage.MentionGroup
	for _, group := range groups {
		if len(group.Members) == 0 {
			slog.Debug("bot: Group has no members", "group_name", group.Name, "chat_id", chatID)

			continue
		}

		withMembers = append(withMembers, group)
	}

	if len(withMembers) == 0 {
		slog.Debug("bot: No members to mention", "chat_id", chatID)
		b.sendNotice(ctx, chatID, md(lang, "mention.none"), originalMessage, command)

		return
	}

	if !b.allowMention(ctx, chatID, withMembers, originalMessage, command, actor) {
		return
	}

	budget := b.maxMentions // 0 = unlimited
	skipped := 0

	var groupNames []string
	var groupLines []string
	var buttons []storage.MentionGroup
	for _, group := range withMembers {
		members := group.Members

		if b.maxMentions > 0 {
			if budget < len(members) {
				skipped += len(members) - budget
				members = members[:budget]
			}

			budget -= len(members)
		}

		groupNames = append(groupNames, group.Name)
		buttons = append(buttons, group)

		if len(members) == 0 {
			continue
		}

		mentions := b.formatMentions(members)
		groupLines = append(groupLines, fmt.Sprintf("%s: %s", escapeMarkdownV2(group.Name), strings.Join(mentions, ", ")))
	}

	header := fmt.Sprintf("⚠️ %s ⚠️", escapeMarkdownV2(strings.Join(groupNames, ", ")))
	finalText := header + "\n\n"
	if note != "" {
		finalText += escapeMarkdownV2(note) + "\n\n"
	}

	finalText += strings.Join(groupLines, "\n")

	if skipped > 0 {
		finalText += "\n\n" + md(lang, "mention.skipped", skipped, b.maxMentions)
	}

	slog.Debug("bot: Sending mentions", "chat_id", chatID, "message_length", len(finalText), "skipped", skipped)
	b.sendPost(ctx, chatID, finalText, originalMessage, joinLeaveKeyboard(lang, buttons))
}

// allowMention applies the per-group and per-user cooldowns. When a mention is throttled it
// posts one short notice per cooldown window and returns false. Chat admins are exempt.
func (b *Bot) allowMention(ctx context.Context, chatID int64, groups []storage.MentionGroup, originalMessage, command *t.Message, actor *t.User) bool {
	if b.groupCooldown <= 0 && b.userCooldown <= 0 {
		return true
	}

	var rules []cooldownRule

	for _, group := range groups {
		rules = append(rules, cooldownRule{key: fmt.Sprintf("g:%d:%d", chatID, group.ID), window: b.groupCooldown})
	}

	if actor != nil {
		rules = append(rules, cooldownRule{key: fmt.Sprintf("u:%d:%d", chatID, actor.ID), window: b.userCooldown})
	}

	res := b.cooldowns.reserve(b.clock(), rules)
	if !res.blocked {
		return true
	}

	// Chat admins are exempt; this may call the Telegram API, so it happens outside the tracker's lock
	if actor != nil && (actor.ID == anonymousAdminBotID || b.isChatAdmin(ctx, chatID, actor.ID)) {
		return true
	}

	notify := b.cooldowns.firstNotice(res.key)

	slog.Debug("bot: Mention throttled", "chat_id", chatID, "wait", res.wait.String(), "notify", notify)

	if notify {
		seconds := int((res.wait + time.Second - 1) / time.Second)
		b.sendNotice(ctx, chatID, md(langOf(actor), "throttle.wait", seconds), originalMessage, command)
	}

	return false
}
