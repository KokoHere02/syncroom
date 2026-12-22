package learningaudit

import "testing"

func TestDetectLicense(t *testing.T) {
	tests := []struct {
		name          string
		value         any
		code          string
		known         bool
		allowed       bool
		nonCommercial bool
		noDerivatives bool
	}{
		{
			name:    "cc by sa url",
			value:   "https://creativecommons.org/licenses/by-sa/4.0/",
			code:    "CC-BY-SA",
			known:   true,
			allowed: true,
		},
		{
			name:          "cc by nc sa url",
			value:         "https://creativecommons.org/licenses/by-nc-sa/4.0/",
			code:          "CC-BY-NC-SA",
			known:         true,
			allowed:       true,
			nonCommercial: true,
		},
		{
			name:          "cc by nc nd",
			value:         "CC BY-NC-ND 4.0",
			code:          "CC-BY-NC-ND",
			known:         true,
			nonCommercial: true,
			noDerivatives: true,
		},
		{
			name:    "public domain",
			value:   map[string]any{"name": "Public Domain Mark"},
			code:    "public-domain",
			known:   true,
			allowed: true,
		},
		{
			name:    "cc0 url is distinguished from public domain mark",
			value:   map[string]any{"id": "https://creativecommons.org/publicdomain/zero/1.0/"},
			code:    "CC0-1.0",
			known:   true,
			allowed: true,
		},
		{
			name:    "json ld at id license",
			value:   map[string]any{"@id": "https://creativecommons.org/licenses/by/4.0/"},
			code:    "CC-BY",
			known:   true,
			allowed: true,
		},
		{
			name:  "unknown",
			value: "",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			info := detectLicense(test.value)
			if info.Code != test.code || info.Known != test.known || info.Allowed != test.allowed ||
				info.NonCommercial != test.nonCommercial || info.NoDerivatives != test.noDerivatives {
				t.Fatalf("detectLicense() = %+v", info)
			}
		})
	}
}
