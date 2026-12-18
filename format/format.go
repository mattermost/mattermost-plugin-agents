// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package format

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
)

// AgentInfo holds display fields for formatting an AI agent list (e.g. MCP tool output).
type AgentInfo struct {
	ID          string
	DisplayName string
	Username    string
}

// AgentList formats discovered agents as a numbered list for LLM-facing text.
// When currentBotUserID matches an agent's ID, a marker line is added for that row.
func AgentList(agents []AgentInfo, currentBotUserID string) string {
	if len(agents) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d agent(s):\n\n", len(agents))
	for i, a := range agents {
		fmt.Fprintf(&b, "%d. %s\n", i+1, a.DisplayName)
		fmt.Fprintf(&b, "   ID: %s\n", a.ID)
		fmt.Fprintf(&b, "   Username: @%s\n", a.Username)
		if currentBotUserID != "" && a.ID == currentBotUserID {
			b.WriteString("   ** This is YOU (the current agent) **\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func ThreadData(data *mmapi.ThreadData) string {
	var result strings.Builder
	for _, post := range data.Posts {
		username := "unknown"
		if user := data.UsersByID[post.UserId]; user != nil {
			username = user.Username
		}
		if post.CreateAt > 0 {
			fmt.Fprintf(&result, "%s (%s): %s\n\n", username, TimeFromMillis(post.CreateAt), PostBody(post))
		} else {
			fmt.Fprintf(&result, "%s: %s\n\n", username, PostBody(post))
		}
	}

	return result.String()
}

func PostBody(post *model.Post) string {
	attachments := post.Attachments()
	if len(attachments) > 0 {
		result := strings.Builder{}
		result.WriteString(post.Message)
		for _, attachment := range attachments {
			result.WriteString("\n")
			if attachment.Pretext != "" {
				result.WriteString(attachment.Pretext)
				result.WriteString("\n")
			}
			if attachment.Title != "" {
				result.WriteString(attachment.Title)
				result.WriteString("\n")
			}
			if attachment.Text != "" {
				result.WriteString(attachment.Text)
				result.WriteString("\n")
			}
			for _, field := range attachment.Fields {
				value, err := json.Marshal(field.Value)
				if err != nil {
					continue
				}
				result.WriteString(field.Title)
				result.WriteString(": ")
				result.Write(value)
				result.WriteString("\n")
			}

			if attachment.Footer != "" {
				result.WriteString(attachment.Footer)
				result.WriteString("\n")
			}
		}
		return result.String()
	}
	return post.Message
}

// AuthoredPost formats a post body with the username of its author for LLM
// consumption.
func AuthoredPost(post *model.Post, username string) string {
	return "@" + username + ": " + PostBody(post)
}

// TimeFromMillis formats a Unix-milliseconds timestamp as RFC3339 UTC for
// LLM consumption. Returns "" for non-positive values so callers/templates
// can omit the attribute when the timestamp is unknown.
func TimeFromMillis(millis int64) string {
	if millis <= 0 {
		return ""
	}
	return time.UnixMilli(millis).UTC().Format(time.RFC3339)
}

// writeHeader writes a bold "**label**:" header line, or nothing when label is empty.
func writeHeader(w *strings.Builder, label string) {
	if label != "" {
		fmt.Fprintf(w, "**%s**:\n", label)
	}
}

// PostEntry holds pre-resolved data for formatting a single post.
// Used by MCP tools and other callers that need structured post output.
type PostEntry struct {
	// Header components
	HeaderLabel     string  // e.g. "Post 1", "Result 3"
	Username        string  // resolved username; "" → "Unknown User"
	Score           float32 // >0 means show "(Score: X.XX)" — search only
	ReplyAnnotation string  // e.g. "(reply to Post 2)" — appended to header

	// The source post
	Post *model.Post

	// Optional context metadata (search results show per-result channel info)
	ChannelName string
	TeamName    string
	ShowChannel bool // show Channel ID line

}

// FormatPost writes a single formatted post entry to the builder.
func WritePost(w *strings.Builder, entry PostEntry) {
	username := entry.Username
	if username == "" {
		username = "Unknown User"
	}

	// Header line
	if entry.Score > 0 {
		fmt.Fprintf(w, "**%s** (Score: %.2f) by %s", entry.HeaderLabel, entry.Score, username)
	} else {
		fmt.Fprintf(w, "**%s** by %s", entry.HeaderLabel, username)
	}
	if entry.ReplyAnnotation != "" {
		fmt.Fprintf(w, " %s", entry.ReplyAnnotation)
	}
	w.WriteString(":\n")

	// Optional channel/team context
	if entry.ChannelName != "" {
		if entry.TeamName != "" {
			fmt.Fprintf(w, "Channel: %s (Team: %s)\n", entry.ChannelName, entry.TeamName)
		} else {
			fmt.Fprintf(w, "Channel: %s\n", entry.ChannelName)
		}
	}

	// Post ID
	fmt.Fprintf(w, "Post ID: %s\n", entry.Post.Id)

	// Optional Channel ID
	if entry.ShowChannel {
		fmt.Fprintf(w, "Channel ID: %s\n", entry.Post.ChannelId)
	}

	// Optional Root ID
	if entry.Post.RootId != "" {
		fmt.Fprintf(w, "Root ID: %s\n", entry.Post.RootId)
	}

	// Optional Priority
	if entry.Post.Metadata != nil && entry.Post.Metadata.Priority != nil {
		writePostPriority(w, entry.Post.Metadata.Priority)
	}

	// Timestamp (only when available)
	if entry.Post.CreateAt > 0 {
		fmt.Fprintf(w, "Time: %s\n", TimeFromMillis(entry.Post.CreateAt))
	}

	fmt.Fprintf(w, "Message: %s\n", PostBody(entry.Post))
	if !writePostAttachments(w, entry.Post.Metadata, entry.Post.FileIds) {
		w.WriteString("\n")
	}
}

// writePostPriority writes a single Priority line when priority metadata has any active settings.
func writePostPriority(w *strings.Builder, p *model.PostPriority) {
	if p == nil {
		return
	}
	label := ""
	if p.Priority != nil {
		label = strings.TrimSpace(*p.Priority)
	}
	var flags []string
	if p.RequestedAck != nil && *p.RequestedAck {
		flags = append(flags, "acknowledgement requested")
	}
	if p.PersistentNotifications != nil && *p.PersistentNotifications {
		flags = append(flags, "persistent notifications")
	}
	if label == "" && len(flags) == 0 {
		return
	}
	switch {
	case label != "" && len(flags) > 0:
		fmt.Fprintf(w, "Priority: %s (%s)\n", label, strings.Join(flags, ", "))
	case label != "":
		fmt.Fprintf(w, "Priority: %s\n", label)
	default:
		fmt.Fprintf(w, "Priority: standard (%s)\n", strings.Join(flags, ", "))
	}
}

// PostInfoEntry holds data for formatting a single post's metadata/context.
type PostInfoEntry struct {
	PostID   string
	PostInfo *model.PostInfo
}

// WritePostInfo writes a post's channel/team context metadata to the builder.
func WritePostInfo(w *strings.Builder, entry PostInfoEntry) {
	w.WriteString("Post Information:\n")
	fmt.Fprintf(w, "Post ID: %s\n", entry.PostID)
	fmt.Fprintf(w, "Channel ID: %s\n", entry.PostInfo.ChannelId)
	if entry.PostInfo.ChannelDisplayName != "" {
		fmt.Fprintf(w, "Channel: %s\n", entry.PostInfo.ChannelDisplayName)
	}
	fmt.Fprintf(w, "Channel Type: %s\n", entry.PostInfo.ChannelType)
	if entry.PostInfo.TeamId != "" {
		if entry.PostInfo.TeamDisplayName != "" {
			fmt.Fprintf(w, "Team: %s (ID: %s)\n", entry.PostInfo.TeamDisplayName, entry.PostInfo.TeamId)
		} else {
			fmt.Fprintf(w, "Team ID: %s\n", entry.PostInfo.TeamId)
		}
	}
	fmt.Fprintf(w, "You are a member of this channel: %t\n", entry.PostInfo.HasJoinedChannel)
	fmt.Fprintf(w, "You are a member of this team: %t\n", entry.PostInfo.HasJoinedTeam)
	w.WriteString("\n")
}

// WritePostAcknowledgements writes a post's priority settings and user acknowledgements.
// usernames maps user IDs to usernames; missing IDs fall back to the raw user ID.
func WritePostAcknowledgements(w *strings.Builder, postID string, priority *model.PostPriority, acks []*model.PostAcknowledgement, usernames map[string]string) {
	fmt.Fprintf(w, "Acknowledgements for post %s:\n", postID)
	writePostPriority(w, priority)
	if len(acks) == 0 {
		w.WriteString("Acknowledged by (0): (none)\n")
		return
	}
	fmt.Fprintf(w, "Acknowledged by (%d):\n", len(acks))
	for _, ack := range acks {
		if ack == nil {
			continue
		}
		name := usernames[ack.UserId]
		if name == "" {
			name = ack.UserId
		}
		if ts := TimeFromMillis(ack.AcknowledgedAt); ts != "" {
			fmt.Fprintf(w, "- %s (%s)\n", name, ts)
		} else {
			fmt.Fprintf(w, "- %s\n", name)
		}
	}
}

// ScheduledPostEntry holds data for formatting a single scheduled post.
type ScheduledPostEntry struct {
	HeaderLabel   string // e.g. "Scheduled Post 1"; empty to omit
	ScheduledPost *model.ScheduledPost
	ChannelName   string // resolved channel display name, optional
}

// WriteScheduledPost writes a formatted scheduled post entry to the builder.
func WriteScheduledPost(w *strings.Builder, entry ScheduledPostEntry) {
	writeHeader(w, entry.HeaderLabel)
	sp := entry.ScheduledPost
	fmt.Fprintf(w, "ID: %s\n", sp.Id)
	fmt.Fprintf(w, "Channel ID: %s\n", sp.ChannelId)
	if entry.ChannelName != "" {
		fmt.Fprintf(w, "Channel: %s\n", entry.ChannelName)
	}
	if sp.RootId != "" {
		fmt.Fprintf(w, "Root ID: %s\n", sp.RootId)
	}
	if sp.ScheduledAt > 0 {
		fmt.Fprintf(w, "Scheduled for: %s\n", TimeFromMillis(sp.ScheduledAt))
	}
	if sp.ErrorCode != "" {
		fmt.Fprintf(w, "Error: %s\n", sp.ErrorCode)
	}
	fmt.Fprintf(w, "Message: %s\n", sp.Message)
	if !writePostAttachments(w, sp.Metadata, sp.FileIds) {
		w.WriteString("\n")
	}
}

// DraftEntry holds data for formatting a single message draft.
type DraftEntry struct {
	HeaderLabel string // e.g. "Draft 1"; empty to omit
	Draft       *model.Draft
}

// WriteDraft writes a formatted draft entry to the builder.
func WriteDraft(w *strings.Builder, entry DraftEntry) {
	writeHeader(w, entry.HeaderLabel)
	d := entry.Draft
	fmt.Fprintf(w, "Channel ID: %s\n", d.ChannelId)
	if d.RootId != "" {
		fmt.Fprintf(w, "Root ID: %s\n", d.RootId)
	}
	if d.UpdateAt > 0 {
		fmt.Fprintf(w, "Last updated: %s\n", TimeFromMillis(d.UpdateAt))
	}
	fmt.Fprintf(w, "Message: %s\n", d.Message)
	if !writePostAttachments(w, d.Metadata, d.FileIds) {
		w.WriteString("\n")
	}
}

// WriteReactions writes a post's emoji reactions grouped by emoji, with the
// reacting usernames, to the builder. usernames maps user IDs to usernames.
func WriteReactions(w *strings.Builder, postID string, reactions []*model.Reaction, usernames map[string]string) {
	fmt.Fprintf(w, "Reactions on post %s:\n", postID)
	if len(reactions) == 0 {
		w.WriteString("(none)\n")
		return
	}

	// Group by emoji name, preserving first-seen order.
	order := make([]string, 0)
	byEmoji := make(map[string][]string)
	for _, r := range reactions {
		if _, ok := byEmoji[r.EmojiName]; !ok {
			order = append(order, r.EmojiName)
		}
		name := usernames[r.UserId]
		if name == "" {
			name = r.UserId
		}
		byEmoji[r.EmojiName] = append(byEmoji[r.EmojiName], name)
	}

	for _, emoji := range order {
		users := byEmoji[emoji]
		fmt.Fprintf(w, ":%s: (%d) — %s\n", emoji, len(users), strings.Join(users, ", "))
	}
}

// EmojiEntry holds data for formatting a single custom emoji.
type EmojiEntry struct {
	HeaderLabel string
	Emoji       *model.Emoji
	CreatorName string
}

// WriteEmoji writes a formatted custom emoji entry to the builder.
func WriteEmoji(w *strings.Builder, entry EmojiEntry) {
	writeHeader(w, entry.HeaderLabel)
	fmt.Fprintf(w, "Name: :%s:\n", entry.Emoji.Name)
	fmt.Fprintf(w, "ID: %s\n", entry.Emoji.Id)
	if entry.CreatorName != "" {
		fmt.Fprintf(w, "Created by: %s\n", entry.CreatorName)
	}
	w.WriteString("\n")
}

// WriteTeamUnread writes a single team's unread counts to the builder.
func WriteTeamUnread(w *strings.Builder, unread *model.TeamUnread) {
	fmt.Fprintf(w, "Team %s: %d unread messages, %d mentions, %d unread threads, %d thread mentions\n",
		unread.TeamId, unread.MsgCount, unread.MentionCount, unread.ThreadCount, unread.ThreadMentionCount)
}

// WriteChannelUnread writes a channel's unread counts to the builder.
func WriteChannelUnread(w *strings.Builder, unread *model.ChannelUnread) {
	w.WriteString("Channel Unread Counts:\n")
	fmt.Fprintf(w, "Channel ID: %s\n", unread.ChannelId)
	if unread.TeamId != "" {
		fmt.Fprintf(w, "Team ID: %s\n", unread.TeamId)
	}
	fmt.Fprintf(w, "Unread messages: %d\n", unread.MsgCount)
	fmt.Fprintf(w, "Mentions: %d\n", unread.MentionCount)
}

// ThreadSummaryEntry holds data for formatting a single thread from the inbox.
type ThreadSummaryEntry struct {
	HeaderLabel string
	Thread      *model.ThreadResponse
	Username    string // root post author
}

// WriteThreadSummary writes a collated-thread summary to the builder.
func WriteThreadSummary(w *strings.Builder, entry ThreadSummaryEntry) {
	writeHeader(w, entry.HeaderLabel)
	tr := entry.Thread
	fmt.Fprintf(w, "Root Post ID: %s\n", tr.PostId)
	fmt.Fprintf(w, "Replies: %d (unread: %d, unread mentions: %d)\n", tr.ReplyCount, tr.UnreadReplies, tr.UnreadMentions)
	if tr.LastReplyAt > 0 {
		fmt.Fprintf(w, "Last reply: %s\n", TimeFromMillis(tr.LastReplyAt))
	}
	wroteAttachments := false
	if tr.Post != nil {
		username := entry.Username
		if username == "" {
			username = "Unknown User"
		}
		fmt.Fprintf(w, "By %s: %s\n", username, PostBody(tr.Post))
		wroteAttachments = writePostAttachments(w, tr.Post.Metadata, tr.Post.FileIds)
	}
	if !wroteAttachments {
		w.WriteString("\n")
	}
}

// WriteChannelStats writes a channel's statistics to the builder.
func WriteChannelStats(w *strings.Builder, stats *model.ChannelStats) {
	w.WriteString("Channel Statistics:\n")
	fmt.Fprintf(w, "Channel ID: %s\n", stats.ChannelId)
	fmt.Fprintf(w, "Members: %d\n", stats.MemberCount)
	fmt.Fprintf(w, "Guests: %d\n", stats.GuestCount)
	fmt.Fprintf(w, "Pinned posts: %d\n", stats.PinnedPostCount)
	fmt.Fprintf(w, "Files: %d\n", stats.FilesCount)
}

// ChannelMemberEntry holds data for formatting a single channel membership record.
type ChannelMemberEntry struct {
	HeaderLabel string
	Member      *model.ChannelMember
	Username    string // resolved, optional
}

// WriteChannelMember writes a channel membership record (roles, mute, last-viewed).
func WriteChannelMember(w *strings.Builder, entry ChannelMemberEntry) {
	writeHeader(w, entry.HeaderLabel)
	m := entry.Member
	fmt.Fprintf(w, "Channel ID: %s\n", m.ChannelId)
	fmt.Fprintf(w, "User ID: %s\n", m.UserId)
	if entry.Username != "" {
		fmt.Fprintf(w, "Username: %s\n", entry.Username)
	}
	if role := MemberRole(m.SchemeAdmin, m.SchemeGuest, m.SchemeUser); role != "" {
		fmt.Fprintf(w, "Role: %s\n", role)
	}
	muted := m.NotifyProps != nil && m.NotifyProps[model.MarkUnreadNotifyProp] == model.ChannelMarkUnreadMention
	fmt.Fprintf(w, "Muted: %t\n", muted)
	if m.LastViewedAt > 0 {
		fmt.Fprintf(w, "Last viewed: %s\n", TimeFromMillis(m.LastViewedAt))
	}
	w.WriteString("\n")
}

// BookmarkEntry holds data for formatting a single channel bookmark.
type BookmarkEntry struct {
	HeaderLabel string
	Bookmark    *model.ChannelBookmarkWithFileInfo
}

// WriteBookmark writes a formatted channel bookmark entry to the builder.
func WriteBookmark(w *strings.Builder, entry BookmarkEntry) {
	writeHeader(w, entry.HeaderLabel)
	b := entry.Bookmark
	fmt.Fprintf(w, "ID: %s\n", b.Id)
	fmt.Fprintf(w, "Name: %s\n", b.DisplayName)
	fmt.Fprintf(w, "Type: %s\n", b.Type)
	if b.LinkUrl != "" {
		fmt.Fprintf(w, "Link: %s\n", b.LinkUrl)
	}
	if b.FileId != "" {
		fmt.Fprintf(w, "File ID: %s\n", b.FileId)
	}
	if b.Emoji != "" {
		fmt.Fprintf(w, "Emoji: %s\n", b.Emoji)
	}
	w.WriteString("\n")
}

// SidebarCategoryEntry holds data for formatting a single sidebar category.
type SidebarCategoryEntry struct {
	HeaderLabel string
	Category    *model.SidebarCategoryWithChannels
}

// WriteSidebarCategory writes a sidebar category and its channel IDs to the builder.
func WriteSidebarCategory(w *strings.Builder, entry SidebarCategoryEntry) {
	writeHeader(w, entry.HeaderLabel)
	c := entry.Category
	fmt.Fprintf(w, "ID: %s\n", c.Id)
	fmt.Fprintf(w, "Name: %s\n", c.DisplayName)
	fmt.Fprintf(w, "Type: %s\n", c.Type)
	if c.Sorting != "" {
		fmt.Fprintf(w, "Sorting: %s\n", c.Sorting)
	}
	if c.Collapsed {
		w.WriteString("Collapsed: true\n")
	}
	if c.Muted {
		w.WriteString("Muted: true\n")
	}
	fmt.Fprintf(w, "Channels (%d): %s\n", len(c.Channels), strings.Join(c.Channels, ", "))
	w.WriteString("\n")
}

// StatusEntry holds data for formatting a single user's presence status.
type StatusEntry struct {
	HeaderLabel string
	Status      *model.Status
	Username    string // resolved, optional
}

// WriteStatus writes a user's presence status to the builder.
func WriteStatus(w *strings.Builder, entry StatusEntry) {
	writeHeader(w, entry.HeaderLabel)
	s := entry.Status
	fmt.Fprintf(w, "User ID: %s\n", s.UserId)
	if entry.Username != "" {
		fmt.Fprintf(w, "Username: %s\n", entry.Username)
	}
	fmt.Fprintf(w, "Status: %s\n", s.Status)
	if s.Status == model.StatusDnd && s.DNDEndTime > 0 {
		t := time.Unix(s.DNDEndTime, 0)
		fmt.Fprintf(w, "Do not disturb until: %s\n", t.UTC().Format(time.RFC3339))
	}
	w.WriteString("\n")
}

// WriteCustomStatus writes a user's custom status (emoji + text + expiry).
func WriteCustomStatus(w *strings.Builder, userID string, cs *model.CustomStatus) {
	fmt.Fprintf(w, "Custom status for user %s:\n", userID)
	if cs == nil || (cs.Emoji == "" && cs.Text == "") {
		w.WriteString("(none set)\n")
		return
	}
	if cs.Emoji != "" {
		fmt.Fprintf(w, "Emoji: :%s:\n", cs.Emoji)
	}
	if cs.Text != "" {
		fmt.Fprintf(w, "Text: %s\n", cs.Text)
	}
	if !cs.ExpiresAt.IsZero() {
		fmt.Fprintf(w, "Expires at: %s\n", cs.ExpiresAt.UTC().Format(time.RFC3339))
	}
}

// CPAFieldEntry holds data for formatting a single Custom Profile Attribute field.
type CPAFieldEntry struct {
	HeaderLabel string
	Field       *model.PropertyField
}

// WriteCPAField writes a Custom Profile Attribute field definition to the builder.
func WriteCPAField(w *strings.Builder, entry CPAFieldEntry) {
	writeHeader(w, entry.HeaderLabel)
	fmt.Fprintf(w, "ID: %s\n", entry.Field.ID)
	fmt.Fprintf(w, "Name: %s\n", entry.Field.Name)
	fmt.Fprintf(w, "Type: %s\n", entry.Field.Type)
	w.WriteString("\n")
}

// CPAFieldSummary returns a deterministic comma-separated summary of CPA fields
// ("Name (id)") for error messages and disambiguation.
func CPAFieldSummary(fields []*model.PropertyField) string {
	if len(fields) == 0 {
		return "(none defined)"
	}
	sorted := make([]*model.PropertyField, 0, len(fields))
	for _, f := range fields {
		if f != nil {
			sorted = append(sorted, f)
		}
	}
	slices.SortFunc(sorted, func(a, b *model.PropertyField) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	parts := make([]string, 0, len(sorted))
	for _, f := range sorted {
		parts = append(parts, fmt.Sprintf("%s (%s)", f.Name, f.ID))
	}
	return strings.Join(parts, ", ")
}

// WritePreferences writes a user's Mattermost preferences sorted by category and name.
func WritePreferences(w *strings.Builder, prefs model.Preferences) {
	if len(prefs) == 0 {
		w.WriteString("Preferences (0): (none)\n")
		return
	}
	sorted := make(model.Preferences, len(prefs))
	copy(sorted, prefs)
	slices.SortFunc(sorted, func(a, b model.Preference) int {
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	fmt.Fprintf(w, "Preferences (%d):\n", len(sorted))
	for _, pref := range sorted {
		fmt.Fprintf(w, "- [%s] %s = %s\n", pref.Category, pref.Name, pref.Value)
	}
}

// TeamMemberEntry holds data for formatting a single team membership record.
type TeamMemberEntry struct {
	HeaderLabel string
	Member      *model.TeamMember
	Username    string // resolved, optional
}

// WriteTeamMember writes a team membership record (roles) to the builder.
func WriteTeamMember(w *strings.Builder, entry TeamMemberEntry) {
	writeHeader(w, entry.HeaderLabel)
	m := entry.Member
	fmt.Fprintf(w, "Team ID: %s\n", m.TeamId)
	fmt.Fprintf(w, "User ID: %s\n", m.UserId)
	if entry.Username != "" {
		fmt.Fprintf(w, "Username: %s\n", entry.Username)
	}
	if role := MemberRole(m.SchemeAdmin, m.SchemeGuest, m.SchemeUser); role != "" {
		fmt.Fprintf(w, "Role: %s\n", role)
	}
	w.WriteString("\n")
}

// WriteTeamStats writes a team's member statistics to the builder.
func WriteTeamStats(w *strings.Builder, stats *model.TeamStats) {
	w.WriteString("Team Statistics:\n")
	fmt.Fprintf(w, "Team ID: %s\n", stats.TeamId)
	fmt.Fprintf(w, "Total members: %d\n", stats.TotalMemberCount)
	fmt.Fprintf(w, "Active members: %d\n", stats.ActiveMemberCount)
}

// BotEntry holds data for formatting a single bot account.
type BotEntry struct {
	HeaderLabel string
	Bot         *model.Bot
}

// WriteBot writes a bot account's details to the builder.
func WriteBot(w *strings.Builder, entry BotEntry) {
	writeHeader(w, entry.HeaderLabel)
	b := entry.Bot
	fmt.Fprintf(w, "User ID: %s\n", b.UserId)
	fmt.Fprintf(w, "Username: %s\n", b.Username)
	if b.DisplayName != "" {
		fmt.Fprintf(w, "Display Name: %s\n", b.DisplayName)
	}
	if b.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", b.Description)
	}
	fmt.Fprintf(w, "Owner ID: %s\n", b.OwnerId)
	if b.DeleteAt != 0 {
		w.WriteString("Disabled: true\n")
	}
	w.WriteString("\n")
}

// GroupEntry holds data for formatting a single group.
type GroupEntry struct {
	HeaderLabel string
	Group       *model.Group
}

// WriteGroup writes a group's metadata to the builder.
func WriteGroup(w *strings.Builder, entry GroupEntry) {
	writeHeader(w, entry.HeaderLabel)
	g := entry.Group
	fmt.Fprintf(w, "ID: %s\n", g.Id)
	if g.Name != nil && *g.Name != "" {
		fmt.Fprintf(w, "Name: %s\n", *g.Name)
	}
	fmt.Fprintf(w, "Display Name: %s\n", g.DisplayName)
	fmt.Fprintf(w, "Source: %s\n", g.Source)
	if g.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", g.Description)
	}
	if g.MemberCount != nil {
		fmt.Fprintf(w, "Member Count: %d\n", *g.MemberCount)
	}
	w.WriteString("\n")
}

// GroupSyncableEntry holds data for formatting a single group syncable.
type GroupSyncableEntry struct {
	HeaderLabel string
	Syncable    *model.GroupSyncable
}

// WriteGroupSyncable writes a group syncable (synced team or channel) to the builder.
func WriteGroupSyncable(w *strings.Builder, entry GroupSyncableEntry) {
	writeHeader(w, entry.HeaderLabel)
	s := entry.Syncable
	fmt.Fprintf(w, "Type: %s\n", s.Type)
	fmt.Fprintf(w, "Syncable ID: %s\n", s.SyncableId)
	if s.ChannelDisplayName != "" {
		fmt.Fprintf(w, "Channel: %s\n", s.ChannelDisplayName)
	}
	if s.TeamDisplayName != "" {
		fmt.Fprintf(w, "Team: %s\n", s.TeamDisplayName)
	}
	if s.TeamID != "" && s.Type == model.GroupSyncableTypeChannel {
		fmt.Fprintf(w, "Team ID: %s\n", s.TeamID)
	}
	fmt.Fprintf(w, "Auto Add: %t\n", s.AutoAdd)
	fmt.Fprintf(w, "Scheme Admin: %t\n", s.SchemeAdmin)
	w.WriteString("\n")
}

// RoleEntry holds data for formatting a single role.
type RoleEntry struct {
	Role *model.Role
}

// WriteRole writes a role definition and its permissions to the builder.
func WriteRole(w *strings.Builder, entry RoleEntry) {
	r := entry.Role
	w.WriteString("Role:\n")
	fmt.Fprintf(w, "ID: %s\n", r.Id)
	fmt.Fprintf(w, "Name: %s\n", r.Name)
	fmt.Fprintf(w, "Display Name: %s\n", r.DisplayName)
	fmt.Fprintf(w, "Permissions (%d): %s\n", len(r.Permissions), strings.Join(r.Permissions, ", "))
	w.WriteString("\n")
}

// IncomingWebhookEntry holds data for formatting an incoming webhook.
type IncomingWebhookEntry struct {
	HeaderLabel string
	Webhook     *model.IncomingWebhook
}

// WriteIncomingWebhook writes an incoming webhook's details to the builder.
func WriteIncomingWebhook(w *strings.Builder, entry IncomingWebhookEntry) {
	writeHeader(w, entry.HeaderLabel)
	h := entry.Webhook
	fmt.Fprintf(w, "ID: %s\n", h.Id)
	fmt.Fprintf(w, "Display Name: %s\n", h.DisplayName)
	fmt.Fprintf(w, "Channel ID: %s\n", h.ChannelId)
	fmt.Fprintf(w, "Team ID: %s\n", h.TeamId)
	if h.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", h.Description)
	}
	w.WriteString("\n")
}

// OutgoingWebhookEntry holds data for formatting an outgoing webhook.
type OutgoingWebhookEntry struct {
	HeaderLabel string
	Webhook     *model.OutgoingWebhook
}

// WriteOutgoingWebhook writes an outgoing webhook's details to the builder.
func WriteOutgoingWebhook(w *strings.Builder, entry OutgoingWebhookEntry) {
	writeHeader(w, entry.HeaderLabel)
	h := entry.Webhook
	fmt.Fprintf(w, "ID: %s\n", h.Id)
	fmt.Fprintf(w, "Display Name: %s\n", h.DisplayName)
	fmt.Fprintf(w, "Channel ID: %s\n", h.ChannelId)
	fmt.Fprintf(w, "Team ID: %s\n", h.TeamId)
	if len(h.TriggerWords) > 0 {
		fmt.Fprintf(w, "Trigger words: %s\n", strings.Join(h.TriggerWords, ", "))
	}
	if len(h.CallbackURLs) > 0 {
		fmt.Fprintf(w, "Callback URLs: %s\n", strings.Join(h.CallbackURLs, ", "))
	}
	w.WriteString("\n")
}

// WriteChannelModerations writes a channel's moderation settings to the builder.
func WriteChannelModerations(w *strings.Builder, moderations []*model.ChannelModeration) {
	w.WriteString("Channel Moderations:\n")
	for _, m := range moderations {
		if m == nil {
			continue
		}
		members := false
		guests := false
		if m.Roles != nil {
			if m.Roles.Members != nil {
				members = m.Roles.Members.Value
			}
			if m.Roles.Guests != nil {
				guests = m.Roles.Guests.Value
			}
		}
		fmt.Fprintf(w, "- %s: members=%t, guests=%t\n", m.Name, members, guests)
	}
}

// BuildPostIndex creates a map from post ID to its 1-based display index.
// Used to generate "(reply to Post N)" annotations.
func BuildPostIndex(posts []*model.Post) map[string]int {
	idx := make(map[string]int, len(posts))
	for i, p := range posts {
		idx[p.Id] = i + 1
	}
	return idx
}

// MemberRole converts scheme booleans to a readable role string.
// Works for both channel and team members.
func MemberRole(schemeAdmin, schemeGuest, schemeUser bool) string {
	switch {
	case schemeAdmin:
		return "admin"
	case schemeGuest:
		return "guest"
	case schemeUser:
		return "member"
	default:
		return ""
	}
}

// UserEntry holds data for formatting a single user.
type UserEntry struct {
	HeaderLabel string      // e.g. "User 1"; empty for member lists
	User        *model.User // the source user
	Role        string      // "admin", "member", "guest", "" — from MemberRole
}

// WriteUser writes a formatted user entry to the builder.
func WriteUser(w *strings.Builder, entry UserEntry) {
	writeHeader(w, entry.HeaderLabel)

	fmt.Fprintf(w, "Username: %s\n", entry.User.Username)
	fmt.Fprintf(w, "ID: %s\n", entry.User.Id)

	if entry.User.FirstName != "" || entry.User.LastName != "" {
		name := strings.TrimSpace(entry.User.FirstName + " " + entry.User.LastName)
		fmt.Fprintf(w, "Name: %s\n", name)
	}

	if entry.User.Email != "" {
		fmt.Fprintf(w, "Email: %s\n", entry.User.Email)
	}

	if entry.User.Nickname != "" {
		fmt.Fprintf(w, "Nickname: %s\n", entry.User.Nickname)
	}

	if entry.User.Position != "" {
		fmt.Fprintf(w, "Position: %s\n", entry.User.Position)
	}

	if entry.User.IsBot {
		w.WriteString("Is Bot: true\n")
	}

	if entry.User.DeleteAt != 0 {
		w.WriteString("Deactivated: true\n")
	}

	if entry.Role != "" {
		fmt.Fprintf(w, "Role: %s\n", entry.Role)
	}

	w.WriteString("\n")
}

// ChannelEntry holds data for formatting a single channel.
type ChannelEntry struct {
	HeaderLabel string         // e.g. "Channel Information:", "1. **General**"; empty to omit
	Channel     *model.Channel // the source channel
	DisplayName string         // shown instead of Channel.DisplayName when set (e.g. a DM placeholder)
	TeamName    string         // resolved team display name
	TeamID      string         // team ID (shown when TeamName is empty but TeamID is set)
	MemberCount int64          // -1 means don't show
	Role        string         // requesting user's role: "admin" | "member" | "guest" | "not_member" | "" (omit)
}

// WriteChannel writes a formatted channel entry to the builder.
func WriteChannel(w *strings.Builder, entry ChannelEntry) {
	if entry.HeaderLabel != "" {
		fmt.Fprintf(w, "%s\n", entry.HeaderLabel)
	}

	fmt.Fprintf(w, "ID: %s\n", entry.Channel.Id)
	fmt.Fprintf(w, "Name: %s\n", entry.Channel.Name)
	displayName := entry.Channel.DisplayName
	if entry.DisplayName != "" {
		displayName = entry.DisplayName
	}
	fmt.Fprintf(w, "Display Name: %s\n", displayName)
	fmt.Fprintf(w, "Type: %s\n", entry.Channel.Type)

	if entry.TeamName != "" {
		fmt.Fprintf(w, "Team: %s (ID: %s)\n", entry.TeamName, entry.Channel.TeamId)
	} else if entry.TeamID != "" {
		fmt.Fprintf(w, "Team ID: %s\n", entry.TeamID)
	}

	if entry.Channel.Purpose != "" {
		fmt.Fprintf(w, "Purpose: %s\n", entry.Channel.Purpose)
	}
	if entry.Channel.Header != "" {
		fmt.Fprintf(w, "Header: %s\n", entry.Channel.Header)
	}

	if entry.Channel.CreateAt > 0 {
		fmt.Fprintf(w, "Created: %s\n", TimeFromMillis(entry.Channel.CreateAt))
	}

	if entry.MemberCount >= 0 {
		fmt.Fprintf(w, "Member Count: %d\n", entry.MemberCount)
	}

	if entry.Role != "" {
		fmt.Fprintf(w, "Your role: %s\n", entry.Role)
	}

	w.WriteString("\n")
}

// TeamEntry holds data for formatting a single team.
type TeamEntry struct {
	Team        *model.Team // the source team
	MemberCount int64       // -1 means don't show
}

// WriteTeam writes a formatted team entry to the builder.
func WriteTeam(w *strings.Builder, entry TeamEntry) {
	w.WriteString("Team Information:\n")
	fmt.Fprintf(w, "ID: %s\n", entry.Team.Id)
	fmt.Fprintf(w, "Name: %s\n", entry.Team.Name)
	fmt.Fprintf(w, "Display Name: %s\n", entry.Team.DisplayName)
	fmt.Fprintf(w, "Type: %s\n", entry.Team.Type)

	if entry.Team.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", entry.Team.Description)
	}

	if entry.Team.CreateAt > 0 {
		fmt.Fprintf(w, "Created: %s\n", TimeFromMillis(entry.Team.CreateAt))
	}

	if entry.MemberCount >= 0 {
		fmt.Fprintf(w, "Member Count: %d\n", entry.MemberCount)
	}
}

// FileDescriptorEntry holds metadata for a file attachment surfaced to the LLM
// without inlining its contents. The File ID is included so the model can pass
// it to the read_file tool to fetch the contents on demand.
type FileDescriptorEntry struct {
	// Number is the 1-based position of the file in the attachment list; it
	// renders as an "Attached File N" header. A zero value omits the header.
	Number   int
	FileInfo *model.FileInfo // the source file
}

const attachedFilesHeader = "Attached files (call the read_file tool with the File ID to read their contents):\n"

// WriteFileDescriptor writes a compact file metadata descriptor to the builder.
func WriteFileDescriptor(w *strings.Builder, entry FileDescriptorEntry) {
	if entry.FileInfo == nil {
		return
	}
	if entry.Number > 0 {
		fmt.Fprintf(w, "**Attached File %d**:\n", entry.Number)
	}

	fmt.Fprintf(w, "Name: %s\n", sanitizeAttachmentName(entry.FileInfo.Name))
	fmt.Fprintf(w, "File ID: %s\n", sanitizeAttachmentName(entry.FileInfo.Id))

	if mime := sanitizeAttachmentName(entry.FileInfo.MimeType); mime != "" {
		fmt.Fprintf(w, "Type: %s\n", mime)
	}

	fmt.Fprintf(w, "Size: %d bytes\n", entry.FileInfo.Size)

	w.WriteString("\n")
}

// WriteFileDescriptors writes the attached-files lead-in and numbered file
// descriptors for all non-nil entries in files. Returns true if at least one
// descriptor was written.
func WriteFileDescriptors(w *strings.Builder, files []*model.FileInfo) bool {
	written := 0
	for _, fi := range files {
		if fi == nil {
			continue
		}
		if written == 0 {
			w.WriteString(attachedFilesHeader)
		}
		written++
		WriteFileDescriptor(w, FileDescriptorEntry{
			Number:   written,
			FileInfo: fi,
		})
	}
	return written > 0
}

// writePostAttachments writes file attachment metadata (or redaction notices)
// for a post-like record. Returns true if anything was written (always ending
// with a trailing blank line).
func writePostAttachments(w *strings.Builder, metadata *model.PostMetadata, fileIDs model.StringArray) bool {
	var files []*model.FileInfo
	redactedCount := 0
	if metadata != nil {
		files = metadata.Files
		redactedCount = metadata.RedactedFileCount
	}

	wrote := WriteFileDescriptors(w, files)
	if redactedCount > 0 {
		for range redactedCount {
			w.WriteString(UnavailableAttachment("", AttachmentForbidden))
			w.WriteString("\n")
		}
		w.WriteString("\n")
		return true
	}
	if wrote {
		return true
	}

	// Fall back to raw FileIds only when metadata did not hydrate Files and no
	// files were redacted by policy.
	idCount := 0
	for _, rawID := range fileIDs {
		id := sanitizeAttachmentName(rawID)
		if id == "" {
			continue
		}
		if idCount == 0 {
			w.WriteString(attachedFilesHeader)
		}
		idCount++
		fmt.Fprintf(w, "**Attached File %d**:\nFile ID: %s\n\n", idCount, id)
	}
	return idCount > 0
}

// InlineFileContent formats an inlined text file attachment with its File ID
// so the model can reference it in tools that accept Mattermost file IDs.
func InlineFileContent(fileInfo *model.FileInfo, content string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "File Name: %s\n", sanitizeAttachmentName(fileInfo.Name))
	if id := sanitizeAttachmentName(fileInfo.Id); id != "" {
		fmt.Fprintf(&b, "File ID: %s\n", id)
	}
	fmt.Fprintf(&b, "Content: %s", content)
	return b.String()
}

// AttachedImage formats a one-line metadata note for an image attachment so
// the model knows its name and File ID for tools that operate on Mattermost
// files. When visionEnabled is false it also explains that the model cannot
// inspect the image contents.
func AttachedImage(fileInfo *model.FileInfo, visionEnabled bool) string {
	name := sanitizeAttachmentName(fileInfo.Name)
	id := sanitizeAttachmentName(fileInfo.Id)

	var subject string
	switch {
	case name != "" && id != "":
		subject = fmt.Sprintf("Image attached: %s (File ID: %s)", name, id)
	case name != "":
		subject = fmt.Sprintf("Image attached: %s", name)
	case id != "":
		subject = fmt.Sprintf("An image is attached (File ID: %s)", id)
	default:
		subject = "An image is attached"
	}

	if !visionEnabled {
		return fmt.Sprintf("[%s. Image input is disabled for this agent, so you cannot see it.]", subject)
	}
	return fmt.Sprintf("[%s]", subject)
}

// OmittedImage holds metadata for an image omitted from an LLM request.
type OmittedImage struct {
	Name   string
	FileID string
	Width  int
	Height int
}

// UnsupportedImageType formats a placeholder for an image whose media type is
// not accepted by the vision pipeline.
func UnsupportedImageType(mimeType string) string {
	return fmt.Sprintf("[Unsupported image type: %s]", sanitizeAttachmentName(mimeType))
}

// UnreadableImage formats a placeholder for an image whose bytes could not be
// read when building an LLM request.
func UnreadableImage() string {
	return "[Error reading image data]"
}

// OmittedImageDimensions formats a placeholder for an image omitted because
// its pixel dimensions exceed the provider's per-side limit.
func OmittedImageDimensions(img OmittedImage, width, height, maxDim int) string {
	detail := formatOmittedImageIdentity(img, false)
	if detail != "" {
		return fmt.Sprintf(
			"[Image omitted because its dimensions (%dx%d) exceed the maximum allowed size of %d pixels per dimension: %s.]",
			width, height, maxDim, detail,
		)
	}
	return fmt.Sprintf(
		"[Image omitted because its dimensions (%dx%d) exceed the maximum allowed size of %d pixels per dimension.]",
		width, height, maxDim,
	)
}

// OmittedImageSize formats a placeholder for an image omitted because its
// base64-encoded size exceeds the provider's per-image byte limit.
func OmittedImageSize(img OmittedImage, encodedBytes, maxBytes int) string {
	detail := formatOmittedImageIdentity(img, true)
	if detail != "" {
		return fmt.Sprintf(
			"[Image omitted because its encoded size (%d bytes) exceeds the maximum allowed size of %d bytes: %s.]",
			encodedBytes, maxBytes, detail,
		)
	}
	return fmt.Sprintf(
		"[Image omitted because its encoded size (%d bytes) exceeds the maximum allowed size of %d bytes.]",
		encodedBytes, maxBytes,
	)
}

// OmittedImageBudget formats a descriptor for an image omitted to stay within
// the request's image count or total byte budget. It includes the file name,
// dimensions, and File ID when available so a future tool can fetch it.
func OmittedImageBudget(img OmittedImage) string {
	detail := formatOmittedImageIdentity(img, true)
	if detail != "" {
		return fmt.Sprintf("[Image omitted to fit request image budget: %s.]", detail)
	}
	return "[Image omitted to fit request image budget.]"
}

func formatOmittedImageIdentity(img OmittedImage, includeDims bool) string {
	name := sanitizeAttachmentName(img.Name)
	id := sanitizeAttachmentName(img.FileID)

	var meta []string
	if includeDims && img.Width > 0 && img.Height > 0 {
		meta = append(meta, fmt.Sprintf("%dx%d", img.Width, img.Height))
	}
	if id != "" {
		meta = append(meta, "File ID: "+id)
	}

	switch {
	case name != "" && len(meta) > 0:
		return fmt.Sprintf("%s (%s)", name, strings.Join(meta, ", "))
	case name != "":
		return name
	case len(meta) > 0:
		return strings.Join(meta, ", ")
	default:
		return ""
	}
}

// UnavailableAttachmentReason says why an attachment's content is not in the
// conversation.
type UnavailableAttachmentReason int

const (
	// AttachmentImageInputDisabled means the agent does not accept images.
	AttachmentImageInputDisabled UnavailableAttachmentReason = iota + 1
	// AttachmentLoadFailed means the file's metadata or bytes could not be read.
	AttachmentLoadFailed
	// AttachmentForbidden means the requesting user may not access the file.
	AttachmentForbidden
)

// maxAttachmentNameRunes bounds a user-controlled filename in a placeholder.
const maxAttachmentNameRunes = 100

// UnavailableAttachment renders a placeholder for an attachment the model
// cannot see. A forbidden attachment is never named, so the model cannot
// reveal files the requesting user has no access to.
func UnavailableAttachment(name string, reason UnavailableAttachmentReason) string {
	name = sanitizeAttachmentName(name)
	switch reason {
	case AttachmentForbidden:
		return "[An attachment here is not available to the requesting user.]"
	case AttachmentImageInputDisabled:
		if name == "" {
			return "[An image is attached. Image input is disabled for this agent, so you cannot see it.]"
		}
		return fmt.Sprintf("[Image attached: %s. Image input is disabled for this agent, so you cannot see it.]", name)
	default:
		if name == "" {
			return "[An attachment could not be loaded.]"
		}
		return fmt.Sprintf("[Attachment %s could not be loaded.]", name)
	}
}

// sanitizeAttachmentName keeps a filename on one line and inside its
// placeholder: control and format characters and brackets are dropped,
// whitespace is collapsed, and long names are cut.
func sanitizeAttachmentName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']':
			return -1
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, name)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if runes := []rune(cleaned); len(runes) > maxAttachmentNameRunes {
		cleaned = string(runes[:maxAttachmentNameRunes]) + "…"
	}
	return cleaned
}
