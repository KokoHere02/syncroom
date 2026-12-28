package room

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"syncroom/internal/mediacatalog"
	"syncroom/internal/room/roomdb"
)

type Fault struct {
	Code    string
	Message string
	Status  int
}

func (f *Fault) Error() string { return f.Message }

var (
	ErrInput  = &Fault{"INVALID_INPUT", "请检查房间名称、人数及其他输入", 400}
	ErrDenied = &Fault{"FORBIDDEN", "没有该房间的操作权限", 403}
	ErrWatch  = &Fault{"MEDIA_FORBIDDEN", "片源不可观看，请联系片源所有者", 403}
	ErrClosed = &Fault{"ROOM_CLOSED", "房间已结束", 409}
	ErrReused = &Fault{"COMMAND_ID_REUSED", "请求标识已用于其他操作", 409}
	ErrFull   = &Fault{"ROOM_FULL", "房间人数已满", 409}
	ErrInvite = &Fault{"INVITE_INVALID", "邀请不存在或已撤销", 410}
	ErrPaused = &Fault{"JOIN_PAUSED", "房主已暂停新成员加入", 409}
)
var uuidPattern = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
var learningRoomMu sync.Mutex

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type Service struct {
	voice     *voiceMedia
	peers     peerHub
	previews  previewHub
	db        *sql.DB
	q         *roomdb.Queries
	limit     int
	live      *presence
	inviteKey [32]byte
	catalog   mediacatalog.Resolver
}

func New(db *sql.DB, limit int, key [32]byte) *Service {
	return &Service{db: db, q: roomdb.New(db), limit: limit, live: newPresence(), inviteKey: key}
}

func (s *Service) ConfigureCatalog(resolver mediacatalog.Resolver) {
	s.catalog = resolver
}

type Settings struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Capacity    int32  `json:"capacity"`
	JoinPolicy  string `json:"join_policy"`
}

func (v Settings) valid() bool {
	return v.Name != "" && utf8.RuneCountInString(v.Name) <= 100 && utf8.RuneCountInString(v.Description) <= 500 && v.Capacity >= 1 && (v.JoinPolicy == "invite_only" || v.JoinPolicy == "paused")
}

type Command struct {
	VoiceSession     string `json:"voice_session_id,omitempty"`
	ReplaceSession   string `json:"replace_session,omitempty"`
	RequestID        string `json:"request_id,omitempty"`
	Decision         string `json:"decision,omitempty"`
	ReplyTo          int64  `json:"reply_to_seq,omitempty"`
	MessageSeq       int64  `json:"message_seq,omitempty"`
	OperationSeq     int64  `json:"operation_seq,omitempty"`
	deletedOwner     bool
	Peer             *PeerSource `json:"peer_source,omitempty"`
	providerLost     bool
	AnnotationID     string   `json:"annotation_id,omitempty"`
	AssetRevision    int64    `json:"asset_revision,omitempty"`
	ExpectedRevision int64    `json:"expected_revision,omitempty"`
	Drawing          *Drawing `json:"drawing,omitempty"`
	Body             string   `json:"body,omitempty"`
	Settings
	Target             string  `json:"target_user_id,omitempty"`
	TargetVersion      int64   `json:"target_membership_version,omitempty"`
	Capability         string  `json:"capability,omitempty"`
	ExpectedGrant      int64   `json:"expected_grant_seq,omitempty"`
	ExpectedShare      int64   `json:"expected_share_revision,omitempty"`
	ShareID            string  `json:"share_id,omitempty"`
	Expires            *int64  `json:"expires_at_ms,omitempty"`
	LeaveAfter         bool    `json:"leave_after_transfer,omitempty"`
	Ban                bool    `json:"ban_rejoin,omitempty"`
	MediaEpoch         int64   `json:"media_epoch,omitempty"`
	PositionMS         *int64  `json:"position_ms,omitempty"`
	Rate               float64 `json:"rate,omitempty"`
	ShareRoom          bool    `json:"share_room,omitempty"`
	ConnectionVersion  int64   `json:"-"`
	Type               string  `json:"type"`
	ID                 string  `json:"command_id"`
	PlaybackResourceID string  `json:"playback_resource_id,omitempty"`
	// MediaVersionID is accepted as a legacy command alias and normalized away before hashing.
	MediaVersionID   string                  `json:"media_version_id,omitempty"`
	CatalogSelection *mediacatalog.Selection `json:"catalog_selection,omitempty"`
	ExpectedVersion  int64                   `json:"expected_settings_version,omitempty"`
	ValidHours       *int32                  `json:"valid_hours,omitempty"`
	MaxUses          *int32                  `json:"max_uses,omitempty"`
	InviteID         string                  `json:"invite_id,omitempty"`
}
type Ack struct {
	EndedAt         int64        `json:"ended_at_ms,omitempty"`
	EndKind         string       `json:"end_kind,omitempty"`
	FinalSeq        int64        `json:"final_seq,omitempty"`
	AnnotationID    string       `json:"annotation_id,omitempty"`
	Revision        int64        `json:"revision,omitempty"`
	Message         *ChatMessage `json:"message,omitempty"`
	Type            string       `json:"type"`
	ID              string       `json:"command_id"`
	RoomID          string       `json:"room_id"`
	Seq             int64        `json:"seq"`
	SettingsVersion int64        `json:"settings_version"`
	InviteID        string       `json:"invite_id,omitempty"`
	ShareID         string       `json:"share_id,omitempty"`
	ShareRevision   int64        `json:"share_revision,omitempty"`
}

func digest(c Command) []byte {
	data, _ := json.Marshal(c)
	h := sha256.Sum256(data)
	return h[:]
}

func (c *Command) normalizeResource() error {
	if c.PlaybackResourceID == "" {
		c.PlaybackResourceID = c.MediaVersionID
	} else if c.MediaVersionID != "" && c.MediaVersionID != c.PlaybackResourceID {
		return ErrInput
	}
	c.MediaVersionID = ""
	return nil
}

func (c *Command) normalizeCatalogSelection() error {
	if c.CatalogSelection == nil {
		return nil
	}
	selection := c.CatalogSelection.Normalized()
	if err := selection.Validate(); err != nil {
		return ErrInput
	}
	c.CatalogSelection = &selection
	return nil
}

func (s *Service) Create(ctx context.Context, actor string, c Command) (Ack, error) {
	c.Name = strings.TrimSpace(c.Name)
	if err := c.normalizeResource(); err != nil {
		return Ack{}, err
	}
	if err := c.normalizeCatalogSelection(); err != nil {
		return Ack{}, err
	}
	catalogCreate := c.CatalogSelection != nil
	if !uuidPattern.MatchString(c.ID) || !c.Settings.valid() ||
		(c.Peer == nil && !catalogCreate && !uuidPattern.MatchString(c.PlaybackResourceID)) ||
		(c.Peer != nil && (catalogCreate || c.PlaybackResourceID != "" || !c.Peer.valid())) ||
		(catalogCreate && (c.PlaybackResourceID != "" || c.AssetRevision != 0)) {
		return Ack{}, ErrInput
	}
	hash := digest(c)
	playbackResourceID := c.PlaybackResourceID
	if catalogCreate {
		if s.db != nil {
			old, err := s.q.CreationReceipt(ctx, roomdb.CreationReceiptParams{ActorID: actor, CommandID: c.ID})
			if err == nil {
				if !bytes.Equal(hash, old.RequestHash) {
					return Ack{}, ErrReused
				}
				return Ack{Type: "ack", ID: c.ID, RoomID: old.RoomID, Seq: old.Seq, SettingsVersion: old.SettingsVersion}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return Ack{}, err
			}
		}
		resolved, err := s.resolveCatalog(ctx, actor, *c.CatalogSelection)
		if err != nil {
			return Ack{}, err
		}
		playbackResourceID = resolved.PlaybackResourceID
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Ack{}, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if _, err = q.LockOwner(ctx, actor); err != nil {
		return Ack{}, err
	}
	old, err := q.CreationReceipt(ctx, roomdb.CreationReceiptParams{ActorID: actor, CommandID: c.ID})
	if err == nil {
		if !bytes.Equal(hash, old.RequestHash) {
			return Ack{}, ErrReused
		}
		return Ack{Type: "ack", ID: c.ID, RoomID: old.RoomID, Seq: old.Seq, SettingsVersion: old.SettingsVersion}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Ack{}, err
	}
	count, err := q.ActiveOwned(ctx, actor)
	if err != nil {
		return Ack{}, err
	}
	limits, err := loadPlatformLimits(ctx, q)
	if err != nil {
		return Ack{}, err
	}
	ownerLimit := s.limit
	if limits.OwnerRooms > 0 {
		ownerLimit = int(limits.OwnerRooms)
	}
	if limits.RoomCapacity > 0 && c.Capacity > limits.RoomCapacity {
		return Ack{}, ErrFull
	}
	if count >= int64(ownerLimit) {
		return Ack{}, &Fault{"ROOM_OWNER_LIMIT_REACHED", fmt.Sprintf("已有 %d 个进行中的房间，请结束其中一个再创建", ownerLimit), 409}
	}
	id := newID()
	now := time.Now().UnixMilli()
	if c.Peer != nil {
		c.PlaybackResourceID = newID()
		err = c.Peer.create(ctx, q, id, actor, c.PlaybackResourceID, now)
	} else {
		var video roomdb.WatchableRow
		video, err = lockedVideo(ctx, q, actor, "", playbackResourceID)
		if err == nil && !catalogCreate && c.AssetRevision != 0 && c.AssetRevision != video.Revision {
			return Ack{}, errMediaChanged
		}
	}
	if err != nil {
		return Ack{}, err
	}
	if catalogCreate {
		c.PlaybackResourceID = playbackResourceID
	}
	err = q.NewRoom(ctx, roomdb.NewRoomParams{ID: id, CreatorID: actor, OwnerID: actor, PlaybackResourceID: c.PlaybackResourceID, Name: c.Name, Description: c.Description, Capacity: c.Capacity, JoinPolicy: c.JoinPolicy, CreatedAtMs: now, UpdatedAtMs: now})
	if err != nil {
		return Ack{}, err
	}
	if limits.InviteHours < 24 {
		if err = q.UpdateInviteRules(ctx, roomdb.UpdateInviteRulesParams{ID: id, InviteValidHours: limits.InviteHours}); err != nil {
			return Ack{}, err
		}
	}
	if err = q.RecordRoomMedia(ctx, roomdb.RecordRoomMediaParams{RoomID: id, PlaybackResourceID: c.PlaybackResourceID, MediaEpoch: 1, FirstSeq: 1}); err != nil {
		return Ack{}, err
	}
	if err = join(ctx, q, id, actor, now); err != nil {
		return Ack{}, err
	}
	if err = writeEvent(ctx, q, id, actor, "room.created", 1, now, map[string]string{"name": c.Name}); err != nil {
		return Ack{}, err
	}
	if err = q.SaveCreation(ctx, roomdb.SaveCreationParams{ActorID: actor, CommandID: c.ID, RequestHash: hash, RoomID: id, CreatedAtMs: now}); err != nil {
		return Ack{}, err
	}
	return Ack{Type: "ack", ID: c.ID, RoomID: id, Seq: 1, SettingsVersion: 1}, tx.Commit()
}

func (s *Service) EnsureLearningRoom(ctx context.Context, actor, playbackResourceID, name string, capacity int32) (string, error) {
	name = strings.TrimSpace(name)
	if !uuidPattern.MatchString(actor) || !uuidPattern.MatchString(playbackResourceID) ||
		name == "" || utf8.RuneCountInString(name) > 100 || capacity < 1 {
		return "", ErrInput
	}
	learningRoomMu.Lock()
	defer learningRoomMu.Unlock()
	var collectionID string
	if err := s.db.QueryRowContext(ctx, `SELECT collection_id FROM playback_resource_origins
 WHERE resource_id=? AND provider='learning'`, playbackResourceID).Scan(&collectionID); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var existing string
	err := s.db.QueryRowContext(ctx, `SELECT r.id FROM rooms r
 LEFT JOIN playback_resource_origins o ON o.resource_id=r.playback_resource_id
 WHERE r.owner_id=? AND r.status='active'
   AND (r.playback_resource_id=? OR (?<>'' AND o.provider='learning' AND o.collection_id=?))
 ORDER BY r.created_at_ms,r.id LIMIT 1`, actor, playbackResourceID, collectionID, collectionID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	ack, err := s.Create(ctx, actor, Command{
		ID: newID(), Type: "room.create", PlaybackResourceID: playbackResourceID,
		Settings: Settings{Name: name, Capacity: capacity, JoinPolicy: "invite_only"},
	})
	if err != nil {
		return "", err
	}
	return ack.RoomID, nil
}

func checkWatch(ctx context.Context, q *roomdb.Queries, actor, id, resource string) error {
	_, err := lockedVideo(ctx, q, actor, id, resource)
	return err
}

func lockedVideo(ctx context.Context, q *roomdb.Queries, actor, id, resource string) (roomdb.WatchableRow, error) {
	var video roomdb.WatchableRow
	_, err := q.LockResource(ctx, resource)
	if err == nil {
		video, err = q.Watchable(ctx, roomdb.WatchableParams{Viewer: actor, RoomID: id, ResourceID: resource})
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrWatch
	}
	return video, err
}
func join(ctx context.Context, q *roomdb.Queries, id, actor string, now int64) error {
	return q.NewMember(ctx, roomdb.NewMemberParams{RoomID: id, UserID: actor, JoinedAtMs: now, StatusChangedAtMs: now})
}
func writeEvent(ctx context.Context, q *roomdb.Queries, id, actor, kind string, seq, now int64, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return q.WriteEvent(ctx, roomdb.WriteEventParams{RoomID: id, ActorID: sql.NullString{String: actor, Valid: actor != ""}, EventType: kind, Seq: seq, CreatedAtMs: now, Payload: data})
}

func (s *Service) ForceEnd(ctx context.Context, id, actor, commandID, reason string) (Ack, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return Ack{}, &Fault{"INVALID_REASON", "请输入 1 至 500 字的结束原因", 400}
	}
	for attempt := 0; attempt < 3; attempt++ {
		ack, err := s.apply(ctx, id, actor, Command{ID: commandID, Type: "admin.force_end", Body: reason}, true)
		if err != errOwnerChanged {
			return ack, err
		}
	}
	return Ack{}, errOwnerChanged
}

var errOwnerChanged = &Fault{"OWNER_CHANGED", "房主刚刚变更，请重试", 409}
var errCatalogUnavailable = &Fault{"MEDIA_CATALOG_UNAVAILABLE", "当前房间不支持按目录选集，请刷新后重试", 409}
var errCatalogMismatch = &Fault{"MEDIA_CATALOG_MISMATCH", "所选剧集不属于当前房间的作品目录", 409}

func (s *Service) ArchiveDeletedOwner(ctx context.Context, id, actor string) error {
	_, err := s.apply(ctx, id, actor, Command{ID: newID(), Type: "room.end", deletedOwner: true}, false)
	return err
}

func (s *Service) resolveCatalog(ctx context.Context, actor string, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	if s.catalog == nil {
		return mediacatalog.Resolution{}, &Fault{"MEDIA_CATALOG_UNAVAILABLE", "播放目录服务暂不可用，请稍后重试", 503}
	}
	resolved, err := s.catalog.ResolveCatalogSelection(ctx, actor, selection)
	if err != nil {
		var fault mediacatalog.Fault
		if errors.As(err, &fault) {
			code, message, status := fault.CatalogFault()
			return mediacatalog.Resolution{}, &Fault{Code: code, Message: message, Status: status}
		}
		return mediacatalog.Resolution{}, err
	}
	if !uuidPattern.MatchString(resolved.PlaybackResourceID) {
		return mediacatalog.Resolution{}, &Fault{"MEDIA_CATALOG_INVALID", "播放目录返回了无效的片源", 502}
	}
	return resolved, nil
}

func (s *Service) Apply(ctx context.Context, id, actor string, c Command) (Ack, error) {
	if c.Type == "admin.force_end" {
		return Ack{}, ErrDenied
	}
	if c.Type != "room.media.select" {
		return s.apply(ctx, id, actor, c, false)
	}
	c.Name = strings.TrimSpace(c.Name)
	if err := c.normalizeResource(); err != nil {
		return Ack{}, err
	}
	if err := c.normalizeCatalogSelection(); err != nil {
		return Ack{}, err
	}
	if c.CatalogSelection == nil || !uuidPattern.MatchString(id) || !uuidPattern.MatchString(c.ID) {
		return Ack{}, ErrInput
	}
	current, err := s.q.GetRoom(ctx, id)
	if err != nil {
		return Ack{}, err
	}
	if current.OwnerID != actor {
		return Ack{}, ErrDenied
	}
	if current.Status != "active" {
		return Ack{}, ErrClosed
	}
	membership, err := s.q.Membership(ctx, roomdb.MembershipParams{RoomID: id, UserID: actor})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && membership.Status != "active") {
		return Ack{}, ErrDenied
	}
	if err != nil {
		return Ack{}, err
	}
	if c.ConnectionVersion != 0 && c.ConnectionVersion != membership.MembershipVersion {
		return Ack{}, ErrMembership
	}
	hash := digest(c)
	receipt, err := s.q.Receipt(ctx, roomdb.ReceiptParams{RoomID: id, ActorID: actor, CommandID: c.ID})
	if err == nil {
		if !bytes.Equal(hash, receipt.RequestHash) {
			return Ack{}, ErrReused
		}
		var ack Ack
		err = json.Unmarshal(receipt.Result, &ack)
		return ack, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Ack{}, err
	}
	if c.MediaEpoch != current.MediaEpoch {
		return Ack{}, errMediaChanged
	}
	origin, err := s.q.GetPlaybackOrigin(ctx, current.PlaybackResourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return Ack{}, errCatalogUnavailable
	}
	if err != nil {
		return Ack{}, err
	}
	selection := *c.CatalogSelection
	if selection.Provider != origin.Provider || selection.CollectionID != origin.CollectionID {
		return Ack{}, errCatalogMismatch
	}
	resolved, err := s.resolveCatalog(ctx, actor, selection)
	if err != nil {
		return Ack{}, err
	}
	return s.applyResolved(ctx, id, actor, c, false, &resolved)
}

func (s *Service) apply(ctx context.Context, id, actor string, c Command, forced bool) (Ack, error) {
	return s.applyResolved(ctx, id, actor, c, forced, nil)
}

func (s *Service) applyResolved(ctx context.Context, id, actor string, c Command, forced bool, resolved *mediacatalog.Resolution) (Ack, error) {
	c.Name = strings.TrimSpace(c.Name)
	if err := c.normalizeResource(); err != nil {
		return Ack{}, err
	}
	if err := c.normalizeCatalogSelection(); err != nil {
		return Ack{}, err
	}
	if (c.Type == "room.media.select" && (resolved == nil || c.CatalogSelection == nil)) ||
		(c.Type != "room.media.select" && c.CatalogSelection != nil) {
		return Ack{}, ErrInput
	}
	if !uuidPattern.MatchString(id) || !uuidPattern.MatchString(c.ID) {
		return Ack{}, ErrInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Ack{}, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	var lockedOwner string
	if forced {
		current, e := q.GetRoom(ctx, id)
		if e != nil {
			return Ack{}, e
		}
		lockedOwner = current.OwnerID
		if _, e = q.LockQuotaOwner(ctx, lockedOwner); e != nil {
			return Ack{}, e
		}
		if _, e = q.IsActiveAdmin(ctx, actor); e != nil {
			if errors.Is(e, sql.ErrNoRows) {
				return Ack{}, ErrDenied
			}
			return Ack{}, e
		}
	}
	if c.deletedOwner {
		var locked string
		if err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=? AND status='deleted' FOR UPDATE", actor).Scan(&locked); err != nil {
			return Ack{}, err
		}
	} else if c.Type == "room.owner.transfer" || c.Type == "room.end" {
		if err = lockOwners(ctx, q, actor, c); err != nil {
			return Ack{}, err
		}
	}
	r, err := q.LockRoom(ctx, id)
	if err != nil {
		return Ack{}, err
	}
	if forced && r.OwnerID != lockedOwner {
		return Ack{}, errOwnerChanged
	}
	membership, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: id, UserID: actor})
	state := membership.Status
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Ack{}, err
	}
	if c.ConnectionVersion != 0 && c.ConnectionVersion != membership.MembershipVersion {
		return Ack{}, ErrMembership
	}
	if !forced && state == "banned" {
		return Ack{}, ErrBanned
	}
	hash := digest(c)
	receipt, err := q.Receipt(ctx, roomdb.ReceiptParams{RoomID: id, ActorID: actor, CommandID: c.ID})
	if err == nil {
		if !bytes.Equal(hash, receipt.RequestHash) {
			return Ack{}, ErrReused
		}
		if !forced && !exitCommand(c.Type) && (state != "active" || (c.Type != "invite.accept" && !participantCommand(c.Type) && actor != r.OwnerID)) {
			return Ack{}, ErrDenied
		}
		var ack Ack
		err = json.Unmarshal(receipt.Result, &ack)
		return ack, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Ack{}, err
	}
	if !forced && c.Type != "invite.accept" && (state != "active" || (c.Type != "member.leave" && !participantCommand(c.Type) && actor != r.OwnerID)) {
		return Ack{}, ErrDenied
	}
	if r.Status != "active" {
		return Ack{}, ErrClosed
	}
	now := time.Now().UnixMilli()
	ack := Ack{Type: "ack", ID: c.ID, RoomID: id, Seq: r.LastSeq, SettingsVersion: r.SettingsVersion}
	if err := settleExpiry(ctx, q, &ack, now); err != nil {
		return Ack{}, err
	}
	if c.Type == "room.media.change" && c.Peer != nil {
		if c.MediaEpoch != r.MediaEpoch {
			return Ack{}, errMediaChanged
		}
		if c.PlaybackResourceID != "" || !c.Peer.valid() {
			return Ack{}, ErrInput
		}
		c.PlaybackResourceID = newID()
		if err = c.Peer.create(ctx, q, r.ID, actor, c.PlaybackResourceID, now); err != nil {
			return Ack{}, err
		}
	}
	event, payload, err := s.applyChange(ctx, q, r, state, actor, c, now, &ack, resolved)
	if err != nil {
		return Ack{}, err
	}
	mediaResourceID := c.PlaybackResourceID
	if c.Type == "room.media.select" && resolved != nil {
		mediaResourceID = resolved.PlaybackResourceID
	}
	if event != "" {
		if c.Type == "admin.force_end" {
			if err = writeForceEndAudit(ctx, tx, r, actor, c, now, ack.FinalSeq); err != nil {
				return Ack{}, err
			}
		}
		ack.Seq++
		if event == "room.media.changed" {
			err = q.RecordRoomMedia(ctx, roomdb.RecordRoomMediaParams{RoomID: id, PlaybackResourceID: mediaResourceID, MediaEpoch: r.MediaEpoch + 1, FirstSeq: ack.Seq})
			if err != nil {
				return Ack{}, err
			}
		}
		if err = q.AdvanceRoom(ctx, roomdb.AdvanceRoomParams{ID: id, LastSeq: ack.Seq, UpdatedAtMs: now}); err != nil {
			return Ack{}, err
		}
		if err = systemMessage(ctx, q, id, ack.Seq, now, actor, event); err != nil {
			return Ack{}, err
		}
		if err = writeEvent(ctx, q, id, actor, event, ack.Seq, now, payload); err != nil {
			return Ack{}, err
		}
	}
	mediaChanged := isMediaCapability(c.Capability) || isScreenShareCommand(c.Type) ||
		c.Type == "capability.request.decide" || c.Type == "member.remove" ||
		c.Type == "member.leave" || c.Type == "room.owner.transfer" ||
		c.Type == "room.end" || c.Type == "admin.force_end"
	if s.voice != nil && mediaChanged {
		refreshAt := time.Now()
		endedShare, shareEnded, refreshErr := refreshVoice(ctx, q, id, refreshAt)
		if refreshErr != nil {
			return Ack{}, refreshErr
		}
		if shareEnded {
			if err = writeScreenShareEvent(ctx, q, id, endedShare.SharerUserID, endedShare, &ack, refreshAt.UnixMilli()); err != nil {
				return Ack{}, err
			}
		}
	}
	data, err := json.Marshal(ack)
	if err != nil {
		return Ack{}, err
	}
	if err = q.SaveReceipt(ctx, roomdb.SaveReceiptParams{RoomID: id, ActorID: actor, CommandID: c.ID, CommandType: c.Type, RequestHash: hash, Seq: ack.Seq, Result: data, CreatedAtMs: now}); err != nil {
		return Ack{}, err
	}
	if err = tx.Commit(); err != nil {
		return Ack{}, err
	}
	if ack.Seq != r.LastSeq {
		s.live.notify(id)
	}
	if s.voice != nil && mediaChanged {
		s.wakeVoice()
	}
	return ack, nil
}

func writeForceEndAudit(ctx context.Context, tx *sql.Tx, r roomdb.Room, actor string, c Command, now, finalSeq int64) error {
	details, err := json.Marshal(map[string]any{
		"command_id": c.ID, "reason": c.Body, "ended_at_ms": now, "final_seq": finalSeq,
	})
	if err != nil {
		return err
	}
	before, err := json.Marshal(map[string]any{
		"status": r.Status, "last_seq": r.LastSeq, "owner_id": r.OwnerID, "settings_version": r.SettingsVersion, "media_epoch": r.MediaEpoch,
	})
	if err != nil {
		return err
	}
	after, err := json.Marshal(map[string]any{
		"status": "ended", "ended_at_ms": now, "ended_by_user_id": actor, "final_seq": finalSeq,
	})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO operation_audit(actor,actor_role,action,target,target_type,target_id,reason,request_id,result,details,before_json,after_json,at_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
		actor, "admin", "room.force_end", r.ID, "room", r.ID, c.Body, c.ID, "success", string(details), string(before), string(after), now)
	return err
}

func (s *Service) applyChange(ctx context.Context, q *roomdb.Queries, r roomdb.Room, state, actor string, c Command, now int64, ack *Ack, resolved *mediacatalog.Resolution) (string, any, error) {
	if annotationCommand(c.Type) {
		return changeAnnotation(ctx, q, r, actor, c, ack, now)
	}
	if playbackCapability(c.Type) != "" {
		if c.providerLost && s.hasProvider(r.ID, r.MediaEpoch, r.OwnerID) {
			return "", nil, nil
		}
		return s.changePlayback(ctx, q, r, actor, c, now)
	}
	if c.Type == "room.media.change" {
		return changeMedia(ctx, q, r, actor, c, now)
	}
	if c.Type == "room.media.select" {
		return changeMediaSelection(ctx, q, r, actor, c, resolved, now)
	}
	if isMemberCommand(c.Type) {
		return "", nil, s.changeMember(ctx, q, r, actor, c, now, ack)
	}
	switch c.Type {
	case "capability.request.create", "capability.request.cancel", "capability.request.decide":
		return s.capabilityRequest(ctx, q, r, actor, c, ack, now)
	case "screen_share.start", "screen_share.stop":
		return s.changeScreenShare(ctx, q, r, actor, c, ack, now)
	case "chat.question.set_status":
		return questionStatus(ctx, q, r, actor, c)
	case "chat.send":
		return sendChat(ctx, q, r, actor, c, ack, now)
	case "room.settings.update":
		if !c.Settings.valid() {
			return "", nil, ErrInput
		}
		if c.ExpectedVersion != r.SettingsVersion {
			return "", nil, &Fault{"SETTINGS_CONFLICT", "设置已更改，请核对最新设置后再保存", 409}
		}
		count, err := q.MemberCount(ctx, r.ID)
		if err != nil {
			return "", nil, err
		}
		limits, err := loadPlatformLimits(ctx, q)
		if err != nil {
			return "", nil, err
		}
		if limits.RoomCapacity > 0 && c.Capacity > limits.RoomCapacity && c.Capacity > r.Capacity {
			return "", nil, ErrFull
		}
		if int64(c.Capacity) < count {
			return "", nil, &Fault{"CAPACITY_TOO_SMALL", "人数上限不能低于当前成员数", 409}
		}
		if c.Name == r.Name && c.Description == r.Description && c.JoinPolicy == r.JoinPolicy && c.Capacity == r.Capacity {
			return "", nil, nil
		}
		ack.SettingsVersion++
		payload := struct {
			Settings
			Version int64 `json:"settings_version"`
		}{c.Settings, ack.SettingsVersion}
		return "room.settings.changed", payload, q.UpdateSettings(ctx, roomdb.UpdateSettingsParams{ID: r.ID, Name: c.Name, Description: c.Description, Capacity: c.Capacity, JoinPolicy: c.JoinPolicy})
	case "room.end", "admin.force_end":
		endedShare, shareEnded, err := endScreenShareForRoom(ctx, q, r.ID, "room_closed", now)
		if err != nil {
			return "", nil, err
		}
		if shareEnded {
			if err = writeScreenShareEvent(ctx, q, r.ID, actor, endedShare, ack, now); err != nil {
				return "", nil, err
			}
		}
		if err := q.CloseRequests(ctx, roomdb.CloseRequestsParams{RoomID: r.ID}); err != nil {
			return "", nil, err
		}
		ack.EndedAt = now
		ack.EndKind = "owner"
		ack.FinalSeq = ack.Seq + 1
		if c.Type == "admin.force_end" {
			ack.EndKind = "admin"
			if err := q.AddForceEnd(ctx, roomdb.AddForceEndParams{RoomID: r.ID, ActorID: actor, CommandID: c.ID, Reason: c.Body, EndedAtMs: now, FinalSeq: ack.Seq + 1}); err != nil {
				return "", nil, err
			}
		}
		if r.Playing {
			duration, err := q.MediaDuration(ctx, r.PlaybackResourceID)
			if err != nil {
				return "", nil, err
			}
			p := timeline(r, duration)
			p.PositionMS = p.position(now)
			p.Playing = false
			if err := p.save(ctx, q, r.ID, now); err != nil {
				return "", nil, err
			}
		}
		return "room.ended", map[string]int64{"ended_at_ms": now}, q.EndRoom(ctx, roomdb.EndRoomParams{ID: r.ID, EndedAtMs: sql.NullInt64{Int64: now, Valid: true}, EndedByUserID: sql.NullString{String: actor, Valid: true}})
	case "invite.rules.update":
		hours, uses := r.InviteValidHours, r.InviteMaxUses
		if c.ValidHours == nil && c.MaxUses == nil {
			return "", nil, ErrInput
		}
		if c.ValidHours != nil {
			hours = *c.ValidHours
		}
		if c.MaxUses != nil {
			uses = *c.MaxUses
		}
		limits, err := loadPlatformLimits(ctx, q)
		if err != nil {
			return "", nil, err
		}
		if hours < 1 || hours > limits.InviteHours || uses < 0 {
			return "", nil, ErrInput
		}
		if hours == r.InviteValidHours && uses == r.InviteMaxUses {
			return "", nil, nil
		}
		return "room.invite_rules.changed", nil, q.UpdateInviteRules(ctx, roomdb.UpdateInviteRulesParams{ID: r.ID, InviteValidHours: hours, InviteMaxUses: uses})
	case "invite.create", "invite.replace":
		if r.JoinPolicy == "paused" {
			return "", nil, ErrPaused
		}
		current, err := q.CurrentInvite(ctx, r.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", nil, err
		}
		if c.Type == "invite.replace" && (current.InviteID == "" || current.InviteID != c.InviteID) {
			return "", nil, &Fault{"INVITE_CHANGED", "邀请已在其他设备更改，请刷新后再试", 409}
		}
		if err == nil {
			if c.Type == "invite.create" && inviteAvailable(current, now) == nil && s.copyToken(current) != "" {
				ack.InviteID = current.InviteID
				return "", nil, nil
			}
			if !current.RevokedAtMs.Valid {
				if err = q.RevokeInvite(ctx, roomdb.RevokeInviteParams{InviteID: current.InviteID, RevokedAtMs: sql.NullInt64{Int64: now, Valid: true}}); err != nil {
					return "", nil, err
				}
			}
			// Keep generation order even for simultaneous requests or a backward clock step.
			now = max(now, current.CreatedAtMs+1)
		}
		if c.ValidHours == nil {
			limits, err := loadPlatformLimits(ctx, q)
			if err != nil {
				return "", nil, err
			}
			hours := min(r.InviteValidHours, limits.InviteHours)
			c.ValidHours = &hours
		}
		if c.MaxUses == nil && r.InviteMaxUses > 0 {
			c.MaxUses = &r.InviteMaxUses
		}
		ack.InviteID = newID()
		return "room.invites.changed", nil, s.createInvite(ctx, q, r.ID, actor, ack.InviteID, c, now)
	case "invite.revoke", "invite.accept":
		inv, err := q.CurrentInvite(ctx, r.ID)
		if err != nil {
			return "", nil, err
		}
		if inv.InviteID != c.InviteID {
			return "", nil, ErrInvite
		}
		if c.Type == "invite.revoke" {
			if inv.RevokedAtMs.Valid {
				return "", nil, nil
			}
			return "room.invites.changed", nil, q.RevokeInvite(ctx, roomdb.RevokeInviteParams{InviteID: inv.InviteID, RevokedAtMs: sql.NullInt64{Int64: now, Valid: true}})
		}
		if state == "active" {
			return "", nil, nil
		}
		if err = inviteAvailable(inv, now); err != nil {
			return "", nil, err
		}
		if r.JoinPolicy == "paused" {
			return "", nil, ErrPaused
		}
		count, err := q.MemberCount(ctx, r.ID)
		if err != nil {
			return "", nil, err
		}
		limits, err := loadPlatformLimits(ctx, q)
		if err != nil {
			return "", nil, err
		}
		if (limits.RoomCapacity > 0 && count >= int64(limits.RoomCapacity)) || count >= int64(r.Capacity) {
			return "", nil, ErrFull
		}
		if err = checkWatch(ctx, q, actor, r.ID, r.PlaybackResourceID); err != nil {
			return "", nil, err
		}
		if err = join(ctx, q, r.ID, actor, now); err != nil {
			return "", nil, err
		}
		return "member.joined", map[string]string{"user_id": actor}, q.UseInvite(ctx, inv.InviteID)
	default:
		return "", nil, ErrInput
	}
}
