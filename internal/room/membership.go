package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"syncroom/internal/room/roomdb"
)

var (
	ErrBanned       = &Fault{"MEMBER_BANNED", "房主已禁止你再次加入房间", 403}
	ErrMembership   = &Fault{"MEMBERSHIP_CHANGED", "成员身份已变更，请重新进入房间", 409}
	errGrantChanged = &Fault{"GRANT_CHANGED", "权限已变更，请核对后再提交", 409}
)

func exitCommand(kind string) bool {
	return kind == "room.end" || kind == "member.leave" || kind == "room.owner.transfer"
}
func isMemberCommand(kind string) bool {
	switch kind {
	case "member.chat.mute", "member.chat.unmute", "member.leave", "room.owner.transfer", "member.remove", "member.unban", "member.capability.grant", "member.capability.revoke":
		return true
	}
	return false
}

// SocketCommand reports whether a command can originate from a room subscription.
func SocketCommand(kind string) bool {
	return participantCommand(kind) || kind == "capability.request.decide" || kind == "room.media.change" || kind == "room.media.select" || kind == "room.end" || kind == "room.settings.update" || isMemberCommand(kind)
}

func lockOwners(ctx context.Context, q *roomdb.Queries, actor string, c Command) error {
	ids := []string{actor}
	if c.Type == "room.owner.transfer" {
		if !uuidPattern.MatchString(c.Target) || strings.EqualFold(c.Target, actor) {
			return ErrInput
		}
		ids = append(ids, strings.ToLower(c.Target))
		sort.Strings(ids)
	}
	for _, id := range ids {
		if _, err := q.LockOwner(ctx, id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrMembership
			}
			return err
		}
	}
	return nil
}

type Grant struct {
	Seq     int64 `json:"grant_seq"`
	Expires int64 `json:"expires_at_ms,omitempty"`
}
type grants map[string]Grant

func grantMap(rows []roomdb.MemberCapability) grants {
	out := grants{}
	for _, g := range rows {
		out[g.Capability] = Grant{g.GrantSeq, g.ExpiresAtMs.Int64}
	}
	return out
}

var capabilityKeys = [...]string{"play_pause", "seek", "rate", "annotate"}

func knownCapability(key string) bool {
	if isMediaCapability(key) {
		return true
	}
	for _, k := range capabilityKeys {
		if k == key {
			return true
		}
	}
	return false
}
func hasGrant(key string, permissions grants, now int64) bool {
	g, ok := permissions[key]
	return ok && (g.Expires == 0 || g.Expires > now)
}
func canControl(key string, owner, active, watch bool, permissions grants, now int64) bool {
	return !isMediaCapability(key) && knownCapability(key) && active && watch && (owner || hasGrant(key, permissions, now))
}

type permissionChange struct {
	actor, target, action, capability string
	before, after                     any
	effective                         int64
}

func (c permissionChange) record(ctx context.Context, q *roomdb.Queries, ack *Ack, event string, public any, now int64) error {
	before, err := json.Marshal(c.before)
	if err != nil {
		return err
	}
	after, err := json.Marshal(c.after)
	if err != nil {
		return err
	}
	ack.Seq++
	if err = writeEvent(ctx, q, ack.RoomID, c.actor, event, ack.Seq, now, public); err != nil {
		return err
	}
	if err = q.LogPermission(ctx, roomdb.LogPermissionParams{RoomID: ack.RoomID, Seq: ack.Seq, TargetUserID: c.target, Action: c.action, Capability: c.capability, BeforeValue: before, AfterValue: after, EffectiveAtMs: c.effective}); err != nil {
		return err
	}
	if err = systemMessage(ctx, q, ack.RoomID, ack.Seq, now, c.target, c.action); err != nil {
		return err
	}
	return q.AdvanceRoom(ctx, roomdb.AdvanceRoomParams{ID: ack.RoomID, LastSeq: ack.Seq, UpdatedAtMs: now})
}
func (s *Service) changeMember(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, now int64, ack *Ack) error {
	target := strings.ToLower(c.Target)
	if c.Type == "member.leave" {
		if actor == r.OwnerID {
			return &Fault{"OWNER_MUST_CHOOSE", "请先转让房主或结束房间", 409}
		}
		target = actor
	} else if !uuidPattern.MatchString(target) || target == r.OwnerID || c.TargetVersion < 1 {
		return ErrInput
	}
	m, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: r.ID, UserID: target})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMembership
	}
	if err != nil {
		return err
	}
	required := "active"
	if c.Type == "member.unban" {
		required = "banned"
	}
	if m.Status != required || c.Type != "member.leave" && m.MembershipVersion != c.TargetVersion {
		return ErrMembership
	}
	rows, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: target})
	if err != nil {
		return err
	}
	rights := grantMap(rows)
	change := permissionChange{actor: actor, target: target, action: c.Type, effective: now}
	if c.Type == "member.chat.mute" || c.Type == "member.chat.unmute" {
		limit, err := chatLimit(ctx, q, r.ID, target)
		if err != nil {
			return err
		}
		if limit.Revision != c.ExpectedRevision {
			return errGrantChanged
		}
		muted := c.Type == "member.chat.mute"
		if limit.Muted == muted {
			return nil
		}
		if err = q.SaveChatLimit(ctx, roomdb.SaveChatLimitParams{RoomID: r.ID, UserID: target, Muted: muted, Revision: ack.Seq + 1}); err != nil {
			return err
		}
		change.before, change.after = limit.Muted, muted
		return change.record(ctx, q, ack, "member.chat.changed", nil, now)
	}
	if c.Type == "member.capability.grant" && isMediaCapability(c.Capability) && s.voice == nil {
		return voiceUnavailable
	}
	if c.Type == "member.capability.grant" {
		if err = q.GrantedRequests(ctx, roomdb.GrantedRequestsParams{RoomID: r.ID, UserID: target, MembershipVersion: m.MembershipVersion, Capability: c.Capability}); err != nil {
			return err
		}
	}
	if c.Type == "member.capability.grant" || c.Type == "member.capability.revoke" {
		return changeGrant(ctx, q, ack, c, change, rights, now)
	}
	setState := func(user, state string) error {
		return q.SetMemberState(ctx, roomdb.SetMemberStateParams{RoomID: r.ID, UserID: user, Status: state, StatusChangedAtMs: now})
	}
	change.before = map[string]any{"status": m.Status, "grants": rights}
	event := "room.members.changed"
	var public any
	var endedShare roomdb.RoomScreenShare
	var shareEnded bool
	switch c.Type {
	case "room.owner.transfer":
		count, err := q.ActiveOwned(ctx, target)
		if err != nil {
			return err
		}
		limits, err := loadPlatformLimits(ctx, q)
		if err != nil {
			return err
		}
		ownerLimit := s.limit
		if limits.OwnerRooms > 0 {
			ownerLimit = int(limits.OwnerRooms)
		}
		if count >= int64(ownerLimit) {
			return &Fault{"ROOM_OWNER_LIMIT_REACHED", "对方的进行中房间已达上限，请选择其他成员", 409}
		}
		video, e := q.Watchable(ctx, roomdb.WatchableParams{RoomID: r.ID, Viewer: actor, ResourceID: r.PlaybackResourceID})
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if video.PeerRoom != "" && r.Playing {
			p := timeline(r, video.DurationMs)
			p.PositionMS = p.position(now)
			p.Playing = false
			if err = p.save(ctx, q, r.ID, now); err != nil {
				return err
			}
		}
		if err = q.TransferRoom(ctx, roomdb.TransferRoomParams{ID: r.ID, OwnerID: target}); err != nil {
			return err
		}
		if c.LeaveAfter {
			if err = setState(actor, "left"); err != nil {
				return err
			}
		}
		event = "room.owner.changed"
		public = map[string]any{"owner_id": target, "previous_owner_id": actor, "left": c.LeaveAfter}
		change.after = public
		endedShare, shareEnded, err = endScreenShareForRoom(ctx, q, r.ID, "owner_changed", now)
		if err != nil {
			return err
		}
	default:
		state := "removed"
		if c.Type == "member.leave" {
			state = "left"
		} else if c.Type == "member.remove" && c.Ban {
			state = "banned"
			change.action = "member.ban"
		}
		if err = setState(target, state); err != nil {
			return err
		}
		change.after = map[string]string{"status": state}
		reason := "removed"
		if c.Type == "member.leave" {
			reason = "left"
		}
		endedShare, shareEnded, err = endScreenShareForUser(ctx, q, r.ID, target, reason, now)
		if err != nil {
			return err
		}
	}
	if err = q.CloseRequests(ctx, roomdb.CloseRequestsParams{RoomID: r.ID, MemberFilter: target}); err != nil {
		return err
	}
	if c.Type == "room.owner.transfer" {
		if err = q.ClearOwnerMute(ctx, roomdb.ClearOwnerMuteParams{RoomID: r.ID, UserID: target}); err != nil {
			return err
		}
		if c.LeaveAfter {
			if err = q.CloseRequests(ctx, roomdb.CloseRequestsParams{RoomID: r.ID, MemberFilter: actor}); err != nil {
				return err
			}
		}
	}
	if err = q.ClearGrants(ctx, roomdb.ClearGrantsParams{RoomID: r.ID, UserID: target}); err != nil {
		return err
	}
	if !shareEnded && s.voice != nil {
		if err = q.BumpVoiceMediaRevision(ctx, r.ID); err != nil {
			return err
		}
	}
	if err = change.record(ctx, q, ack, event, public, now); err != nil {
		return err
	}
	if shareEnded {
		return writeScreenShareEvent(ctx, q, r.ID, actor, endedShare, ack, now)
	}
	return nil
}
func changeGrant(ctx context.Context, q *roomdb.Queries, ack *Ack, c Command, change permissionChange, rights grants, now int64) error {
	if !knownCapability(c.Capability) {
		return ErrInput
	}
	old, exists := rights[c.Capability]
	if old.Seq != c.ExpectedGrant {
		return errGrantChanged
	}
	change.capability = c.Capability
	if exists {
		change.before = old
	}
	var endedShare roomdb.RoomScreenShare
	var shareEnded bool
	if c.Type == "member.capability.grant" {
		if c.Expires != nil {
			return &Fault{"INVALID_EXPIRY", "新授权持续至撤销，请省略截止时间", 400}
		}
		if exists && old.Expires == 0 {
			return nil
		}
		if isMediaCapability(c.Capability) {
			if _, err := requireVoiceSession(ctx, q, ack.RoomID, change.target); err != nil {
				return err
			}
		}
		next := Grant{Seq: ack.Seq + 1}
		if err := q.SetGrant(ctx, roomdb.SetGrantParams{RoomID: ack.RoomID, UserID: change.target, Capability: c.Capability, GrantedBy: change.actor, GrantSeq: next.Seq, GrantedAtMs: now}); err != nil {
			return err
		}
		change.after = next
	} else {
		if !exists {
			return nil
		}
		if err := q.DeleteGrant(ctx, roomdb.DeleteGrantParams{RoomID: ack.RoomID, UserID: change.target, Capability: c.Capability}); err != nil {
			return err
		}
		if c.Capability == publishScreen {
			var err error
			endedShare, shareEnded, err = endScreenShareForUser(ctx, q, ack.RoomID, change.target, "revoked", now)
			if err != nil {
				return err
			}
		}
	}
	if isMediaCapability(c.Capability) && !(c.Capability == publishScreen && shareEnded) {
		if err := q.BumpVoiceMediaRevision(ctx, ack.RoomID); err != nil {
			return err
		}
	}
	if err := change.record(ctx, q, ack, "member.capabilities.changed", nil, now); err != nil {
		return err
	}
	if shareEnded {
		return writeScreenShareEvent(ctx, q, ack.RoomID, change.actor, endedShare, ack, now)
	}
	return nil
}
