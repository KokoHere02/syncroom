package room

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"syncroom/internal/mediacatalog"
	"syncroom/internal/room/roomdb"
)

func tokenFor(key []byte, id string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func (s *Service) createInvite(ctx context.Context, q *roomdb.Queries, id, actor, inviteID string, c Command, now int64) error {
	limits, limitErr := loadPlatformLimits(ctx, q)
	if limitErr != nil {
		return limitErr
	}
	hours := min(int32(24), limits.InviteHours)
	if c.ValidHours != nil {
		hours = *c.ValidHours
	}
	if hours < 1 || hours > limits.InviteHours || (c.MaxUses != nil && *c.MaxUses < 1) {
		return ErrInput
	}
	hash := sha256.Sum256([]byte(tokenFor(s.inviteKey[:], inviteID)))
	var max sql.NullInt32
	if c.MaxUses != nil {
		max = sql.NullInt32{Int32: *c.MaxUses, Valid: true}
	}
	return q.NewInvite(ctx, roomdb.NewInviteParams{InviteID: inviteID, RoomID: id, CreatedByUserID: actor, TokenHash: hash[:], CreatedAtMs: now, ExpiresAtMs: now + int64(hours)*3600000, MaxUses: max})
}
func inviteAvailable(i roomdb.RoomInvite, now int64) error {
	if i.RevokedAtMs.Valid {
		return ErrInvite
	}
	if i.ExpiresAtMs <= now {
		return &Fault{"INVITE_EXPIRED", "邀请已过期，请联系房主获取新链接", 410}
	}
	if i.MaxUses.Valid && i.UsedCount >= i.MaxUses.Int32 {
		return &Fault{"INVITE_EXHAUSTED", "邀请次数已用完，请联系房主", 410}
	}
	return nil
}
func (s *Service) resolve(ctx context.Context, token string) (roomdb.RoomInvite, error) {
	hash := sha256.Sum256([]byte(token))
	i, err := s.q.InviteByHash(ctx, hash[:])
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrInvite
	}
	return i, err
}
func (s *Service) Preview(ctx context.Context, token, actor string) (map[string]string, error) {
	i, err := s.resolve(ctx, token)
	if err != nil {
		return nil, err
	}
	r, err := s.q.GetRoom(ctx, i.RoomID)
	if err != nil {
		return nil, err
	}
	if r.Status != "active" {
		return nil, ErrClosed
	}
	current, err := s.q.CurrentInvite(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	if current.InviteID != i.InviteID || current.RevokedAtMs.Valid {
		return nil, ErrInvite
	}
	state, err := s.q.MemberState(ctx, roomdb.MemberStateParams{RoomID: r.ID, UserID: actor})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if state == "active" {
		return map[string]string{"room_id": r.ID, "name": r.Name}, nil
	}
	if state == "banned" {
		return nil, ErrBanned
	}
	if r.JoinPolicy == "paused" {
		return nil, ErrPaused
	}
	if err = inviteAvailable(current, time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	return map[string]string{"status": "available"}, nil
}
func (s *Service) Accept(ctx context.Context, actor, token string, c Command) (Ack, error) {
	i, err := s.resolve(ctx, token)
	if err != nil {
		return Ack{}, err
	}
	c.InviteID = i.InviteID
	c.Type = "invite.accept"
	return s.Apply(ctx, i.RoomID, actor, c)
}

type Invite struct {
	Revoked bool   `json:"revoked"`
	ID      string `json:"invite_id"`
	Token   string `json:"token,omitempty"`
	Expires int64  `json:"expires_at_ms"`
	Used    int32  `json:"used_count"`
	Max     int32  `json:"max_uses"`
	Status  string `json:"status"`
}

func (s *Service) Invites(ctx context.Context, id, actor string) ([]Invite, error) {
	r, err := s.q.GetRoom(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.OwnerID != actor {
		return nil, ErrDenied
	}
	i, err := s.q.CurrentInvite(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return []Invite{}, nil
	}
	if err != nil {
		return nil, err
	}
	inv := Invite{ID: i.InviteID, Expires: i.ExpiresAtMs, Used: i.UsedCount, Max: i.MaxUses.Int32, Revoked: i.RevokedAtMs.Valid, Status: "有效"}
	if r.Status != "active" {
		inv.Status = "房间已结束"
	} else if e := inviteAvailable(i, time.Now().UnixMilli()); e != nil {
		inv.Status = e.Error()
	} else {
		inv.Token = s.copyToken(i)
		if inv.Token == "" {
			inv.Status = "签名密钥已变更，请重新生成邀请"
		}
	}
	return []Invite{inv}, nil
}

func (s *Service) copyToken(i roomdb.RoomInvite) string {
	token := tokenFor(s.inviteKey[:], i.InviteID)
	hash := sha256.Sum256([]byte(token))
	if hmac.Equal(hash[:], i.TokenHash) {
		return token
	}
	return ""
}

type Member struct {
	Muted        bool   `json:"muted,omitempty"`
	MuteRevision int64  `json:"mute_revision,omitempty"`
	Version      int64  `json:"membership_version"`
	Grants       grants `json:"grants,omitempty"`
	ID           string `json:"user_id"`
	Nickname     string `json:"nickname"`
	Presence     string `json:"presence"`
}
type InviteRules struct {
	ValidHours int32 `json:"valid_hours"`
	MaxUses    int32 `json:"max_uses"`
}
type Snapshot struct {
	Voice             *voiceSnapshot         `json:"voice,omitempty"`
	Requests          []capabilityRequest    `json:"capability_requests,omitempty"`
	Undo              *historyStep           `json:"undo,omitempty"`
	Redo              *historyStep           `json:"redo,omitempty"`
	AssetID           string                 `json:"asset_id,omitempty"`
	Peer              *PeerSource            `json:"peer_source,omitempty"`
	MediaEpoch        int64                  `json:"media_epoch"`
	Playback          *Playback              `json:"playback,omitempty"`
	PlaybackSelection *mediacatalog.Metadata `json:"playback_selection,omitempty"`
	InviteRules       *InviteRules           `json:"invite_rules,omitempty"`
	Access            string                 `json:"media_access"`
	Share             *ShareTarget           `json:"share_target,omitempty"`
	Settings
	ID                 string   `json:"id"`
	OwnerID            string   `json:"owner_id"`
	Status             string   `json:"status"`
	Seq                int64    `json:"last_seq"`
	Version            int64    `json:"settings_version"`
	Title              string   `json:"title"`
	PlaybackResourceID string   `json:"playback_resource_id,omitempty"`
	Members            []Member `json:"members"`
	Banned             []Member `json:"banned,omitempty"`
	ServerTime         int64    `json:"server_time_ms"`
	Self               struct {
		Version int64           `json:"membership_version"`
		Grants  grants          `json:"grants"`
		Role    string          `json:"role"`
		Watch   bool            `json:"can_watch"`
		Control map[string]bool `json:"capabilities"`
		Reason  string          `json:"reason"`
	} `json:"self"`
}

type ShareTarget struct {
	AssetID  string `json:"asset_id"`
	Revision int64  `json:"revision"`
}

func (s *Service) Snapshot(ctx context.Context, id, actor string) (Snapshot, error) {
	var out Snapshot
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	membership, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: id, UserID: actor})
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrDenied
	}
	if err == nil && membership.Status != "active" {
		return out, inactiveMember(membership.Status)
	}
	if err != nil {
		return out, err
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return out, err
	}
	out = Snapshot{Settings: Settings{r.Name, r.Description, r.Capacity, r.JoinPolicy}, ID: id, Status: r.Status, OwnerID: r.OwnerID, Seq: r.LastSeq, Version: r.SettingsVersion, Members: []Member{}}
	video, err := q.Watchable(ctx, roomdb.WatchableParams{Viewer: actor, RoomID: id, ResourceID: r.PlaybackResourceID})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out.MediaEpoch = r.MediaEpoch
	out.ServerTime = time.Now().UnixMilli()
	out.Self.Watch = err == nil
	out.Access = "unavailable"
	if origin, originErr := q.GetPlaybackOrigin(ctx, r.PlaybackResourceID); originErr == nil {
		out.PlaybackSelection = &mediacatalog.Metadata{
			Provider:        origin.Provider,
			CollectionID:    origin.CollectionID,
			CollectionTitle: origin.CollectionTitle,
			ItemKey:         origin.ItemKey,
			ItemTitle:       origin.ItemTitle,
			LineKey:         origin.LineKey,
			LineTitle:       origin.LineTitle,
		}
	} else if !errors.Is(originErr, sql.ErrNoRows) {
		return out, originErr
	}
	if out.Self.Watch {
		p := timeline(r, video.DurationMs)
		p.finish(out.ServerTime)
		out.Playback = &p
		out.Title = video.Title
		out.PlaybackResourceID = r.PlaybackResourceID
		out.AssetID = video.AssetID
		switch {
		case video.Kind == "peer" && video.PeerRoom == id:
			out.Access = "peer"
			out.Peer = &PeerSource{Title: video.Title, Duration: video.DurationMs, Size: video.SizeBytes, Hash: video.FileSha256}
		case video.Kind == "external":
			out.Access = "public"
		case video.PublicationStatus == "published":
			out.Access = "public"
		case video.GrantedRoom == r.ID:
			out.Access = "room"
		default:
			out.Access = "individual"
			if actor == r.OwnerID && actor == video.OwnerID && r.Status == "active" {
				out.Share = &ShareTarget{video.AssetID, video.Revision}
			}
		}
	}
	owner := actor == r.OwnerID
	out.Self.Role = "member"
	if owner {
		out.Self.Role = "owner"
	}
	out.Self.Version = membership.MembershipVersion
	allGrants := map[string]grants{}
	var records []roomdb.MemberCapability
	if owner {
		records, err = q.RoomCapabilities(ctx, id)
	} else {
		records, err = q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: id, UserID: actor})
	}
	if err != nil {
		return out, err
	}
	for _, g := range records {
		if g.ExpiresAtMs.Valid && g.ExpiresAtMs.Int64 <= out.ServerTime {
			continue
		}
		if allGrants[g.UserID] == nil {
			allGrants[g.UserID] = grants{}
		}
		allGrants[g.UserID][g.Capability] = Grant{g.GrantSeq, g.ExpiresAtMs.Int64}
	}
	out.Self.Grants = allGrants[actor]
	if out.Self.Grants == nil {
		out.Self.Grants = grants{}
	}
	out.Self.Control = map[string]bool{}
	for _, key := range capabilityKeys {
		out.Self.Control[key] = canControl(key, owner, r.Status == "active", out.Self.Watch, out.Self.Grants, out.ServerTime)
	}
	if owner && r.Status == "active" {
		out.InviteRules = &InviteRules{ValidHours: r.InviteValidHours, MaxUses: r.InviteMaxUses}
		banned, err := q.BannedMembers(ctx, id)
		if err != nil {
			return out, err
		}
		for _, m := range banned {
			out.Banned = append(out.Banned, Member{ID: m.UserID, Nickname: m.Nickname, Version: m.MembershipVersion})
		}
	}
	switch {
	case r.Status == "ended":
		out.Self.Reason = "房间已结束"
	case !out.Self.Watch:
		out.Self.Reason = ErrWatch.Message
	case !owner:
		out.Self.Reason = "仅房主或获授权成员可用"
	}
	members, err := q.Members(ctx, id)
	if err != nil {
		return out, err
	}
	limits, err := q.RoomChatLimits(ctx, roomdb.RoomChatLimitsParams{RoomID: id, Viewer: actor, OwnerView: owner})
	if err != nil {
		return out, err
	}
	limitMap := make(map[string]roomdb.RoomChatLimit, len(limits))
	for _, limit := range limits {
		limitMap[limit.UserID] = limit
	}
	if r.Status == "active" {
		requests, err := q.RoomRequests(ctx, roomdb.RoomRequestsParams{RoomID: id, Viewer: actor, OwnerView: owner})
		if err != nil {
			return out, err
		}
		for _, v := range requests {
			out.Requests = append(out.Requests, capabilityRequest{v.ID, v.UserID, v.Capability, v.State})
		}
		if out.Self.Control["annotate"] {
			if out.Undo, _, err = historyCandidate(ctx, q, r, actor, "applied"); err != nil {
				return out, err
			}
			if out.Redo, _, err = historyCandidate(ctx, q, r, actor, "undone"); err != nil {
				return out, err
			}
		}
	}
	for _, m := range members {
		member := Member{Muted: limitMap[m.UserID].Muted, MuteRevision: limitMap[m.UserID].Revision, ID: m.UserID, Nickname: m.Nickname, Presence: s.live.status(id, m.UserID), Version: m.MembershipVersion}
		if owner {
			member.Grants = allGrants[m.UserID]
		}
		out.Members = append(out.Members, member)
	}
	if s.voice != nil && r.Status == "active" {
		out.Voice, err = voiceSnapshotFor(
			ctx, q, r, actor,
			owner || hasGrant(publishAudio, out.Self.Grants, out.ServerTime),
			owner || hasGrant(publishVideo, out.Self.Grants, out.ServerTime),
			owner || hasGrant(publishScreen, out.Self.Grants, out.ServerTime),
		)
		if err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}

type Summary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	OwnerID string `json:"owner_id"`
	Count   int64  `json:"member_count"`
	EndedAt int64  `json:"ended_at_ms,omitempty"`
}
type Page struct {
	Items []Summary `json:"items"`
	Next  string    `json:"next_cursor"`
	Owned int64     `json:"owned"`
	Limit int       `json:"owner_limit"`
}

func (s *Service) List(ctx context.Context, actor, scope, cursor, asset string) (Page, error) {
	p := Page{Items: []Summary{}, Limit: s.limit}
	limits, limitErr := loadPlatformLimits(ctx, s.q)
	if limitErr != nil {
		return p, limitErr
	}
	if limits.OwnerRooms > 0 {
		p.Limit = int(limits.OwnerRooms)
	}
	if (scope != "created" && scope != "joined" && !(scope == "all" && asset != "")) ||
		(asset != "" && !uuidPattern.MatchString(asset)) {
		return p, ErrInput
	}
	before := int64(math.MaxInt64)
	id := ""
	if cursor != "" {
		ms, part, ok := strings.Cut(cursor, ".")
		n, err := strconv.ParseInt(ms, 10, 64)
		if !ok || err != nil || !uuidPattern.MatchString(part) {
			return p, ErrInput
		}
		before = n
		id = part
	}
	rows, err := s.q.MyRooms(ctx, roomdb.MyRoomsParams{Viewer: actor, Scope: scope, AssetFilter: asset, BeforeMs: before, BeforeID: id})
	if err != nil {
		return p, err
	}
	for i, row := range rows {
		if i == 30 {
			prev := rows[i-1]
			p.Next = fmt.Sprintf("%d.%s", prev.UpdatedAtMs, prev.ID)
			break
		}
		p.Items = append(p.Items, Summary{row.ID, row.Name, row.Status, row.OwnerID, row.MemberCount, row.EndedAtMs.Int64})
	}
	p.Owned, err = s.q.ActiveOwned(ctx, actor)
	return p, err
}
