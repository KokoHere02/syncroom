package auth

import "testing"

func TestNormalizeLoginIdentifiers(t *testing.T) {
	tests := []struct{ method, input, want string }{
		{"phone", " 13800000000 ", "+8613800000000"},
		{"phone", "+8613800000000", "+8613800000000"},
		{"email", " A.B+Study@Example.Org ", "a.b+study@example.org"},
		{"username", " 学习Straße ", "学习strasse"},
		{"username", "Cafe\u0301", "café"},
		{"username", "13800000000", "13800000000"},
		{"email", "Name <a@example.org>", ""},
		{"phone", "12345", ""},
		{"unknown", "student", ""},
	}
	for _, test := range tests {
		got, err := normalize(test.method, test.input)
		if got.String != test.want || (err != nil) != (test.want == "") {
			t.Errorf("normalize(%q, %q) = %q, %v", test.method, test.input, got.String, err)
		}
	}
}
