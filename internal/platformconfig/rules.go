package platformconfig

import "encoding/json"

const RulesName = "platform_rules"

type Rules struct {
	RoomCapacity int32 `json:"room_capacity"`
	OwnerRooms   int32 `json:"owner_rooms"`
	InviteHours  int32 `json:"invite_hours"`
	FileBytes    int64 `json:"file_bytes"`
	StorageBytes int64 `json:"storage_bytes"`
}

func DecodeRules(raw []byte) (Rules, error) {
	var rules Rules
	if err := json.Unmarshal(raw, &rules); err != nil {
		return Rules{}, err
	}
	return rules, nil
}

func EncodeRules(rules Rules) ([]byte, error) {
	return json.Marshal(rules)
}
