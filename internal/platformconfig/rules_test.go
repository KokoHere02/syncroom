package platformconfig

import "testing"

func TestRulesRoundTrip(t *testing.T) {
	const raw = `{"room_capacity":20,"owner_rooms":3,"invite_hours":720,"file_bytes":1048576,"storage_bytes":2097152}`
	rules, err := DecodeRules([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if rules != (Rules{RoomCapacity: 20, OwnerRooms: 3, InviteHours: 720, FileBytes: 1048576, StorageBytes: 2097152}) {
		t.Fatalf("decoded rules = %+v", rules)
	}
	encoded, err := EncodeRules(rules)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != raw {
		t.Fatalf("encoded rules = %s", encoded)
	}
}

func TestDecodeRulesRejectsInvalidJSON(t *testing.T) {
	for _, raw := range []string{`{`, `{"room_capacity":"20"}`} {
		if _, err := DecodeRules([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid rules %q", raw)
		}
	}
}
