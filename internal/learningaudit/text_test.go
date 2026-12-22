package learningaudit

import "testing"

func TestCleanTextPreservesNumericInequalities(t *testing.T) {
	got := cleanText("Solve x &lt; 5 and y &gt; 2. &lt;p&gt;Done&lt;/p&gt;")
	want := "Solve x < 5 and y > 2. Done"
	if got != want {
		t.Fatalf("cleanText() = %q, want %q", got, want)
	}
}

func TestLocalizedTextPrefersChineseThenEnglishThenGerman(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{
			name:  "language map prefers chinese",
			value: map[string]any{"en": "Calculus", "zh": "微积分"},
			want:  "微积分",
		},
		{
			name:  "language map prefers english over german",
			value: map[string]any{"de": "Analysis", "en": "Analysis I"},
			want:  "Analysis I",
		},
		{
			name:  "json ld value uses language",
			value: []any{map[string]any{"@value": "德语标题", "@language": "de"}, map[string]any{"@value": "English title", "@language": "en"}},
			want:  "English title",
		},
		{
			name:  "other language is used as fallback",
			value: map[string]any{"fr": "Mathématiques"},
			want:  "Mathématiques",
		},
		{
			name:  "non language object uses label fields",
			value: map[string]any{"id": "https://example.org/provider", "type": "Service", "name": "Open University"},
			want:  "Open University",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := localizedText(test.value); got != test.want {
				t.Fatalf("localizedText() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFirstURLReadsNestedValue(t *testing.T) {
	value := map[string]any{"url": map[string]any{"@value": "https://example.org/course"}}
	if got := firstURL(value); got != "https://example.org/course" {
		t.Fatalf("firstURL() = %q", got)
	}
}
