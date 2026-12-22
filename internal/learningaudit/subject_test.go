package learningaudit

import "testing"

func TestClassifySubject(t *testing.T) {
	tests := []struct {
		name      string
		input     subjectInput
		matched   bool
		confirmed bool
	}{
		{
			name:      "chinese native curriculum",
			input:     subjectInput{Subject: SubjectChinese, Title: "大学语文"},
			matched:   true,
			confirmed: true,
		},
		{
			name: "mandarin degree course is excluded even with literature wording",
			input: subjectInput{
				Subject: SubjectChinese,
				Title:   "Mandarin Chinese Language and Literature",
				Topics:  []string{"Chinese Language and Literature"},
			},
			matched: false,
		},
		{
			name:    "chinese as foreign language is not chinese language arts",
			input:   subjectInput{Subject: SubjectChinese, Title: "Learn Chinese for Beginners", Topics: []string{"Chinese"}},
			matched: false,
		},
		{
			name:    "mandarin course is rejected",
			input:   subjectInput{Subject: SubjectChinese, Title: "Mandarin Chinese Conversation", Topics: []string{"Language"}},
			matched: false,
		},
		{
			name:      "english grammar course",
			input:     subjectInput{Subject: SubjectEnglish, Title: "English Grammar for Beginners"},
			matched:   true,
			confirmed: true,
		},
		{
			name:    "english literature with english topic is excluded",
			input:   subjectInput{Subject: SubjectEnglish, Title: "English Literature", Topics: []string{"English"}},
			matched: false,
		},
		{
			name:    "efl substring inside reflection does not match english",
			input:   subjectInput{Subject: SubjectEnglish, Title: "Reflection and Writing"},
			matched: false,
		},
		{
			name:    "esl substring inside tesla does not match english",
			input:   subjectInput{Subject: SubjectEnglish, Title: "Tesla Engineering"},
			matched: false,
		},
		{
			name:      "esl acronym as a word matches english",
			input:     subjectInput{Subject: SubjectEnglish, Title: "ESL Academic Writing"},
			matched:   true,
			confirmed: true,
		},
		{
			name:      "esl acronym next to chinese text matches english",
			input:     subjectInput{Subject: SubjectEnglish, Title: "ESL英语写作"},
			matched:   true,
			confirmed: true,
		},
		{
			name:      "technical writing with literature topic is still english learning",
			input:     subjectInput{Subject: SubjectEnglish, Title: "Graduate Technical Writing Workshop", Topics: []string{"Humanities", "Literature"}},
			matched:   true,
			confirmed: true,
		},
		{
			name:    "writing short stories is not english language learning",
			input:   subjectInput{Subject: SubjectEnglish, Title: "Writing and Reading Short Stories", Topics: []string{"Humanities", "Literature"}},
			matched: false,
		},
		{
			name:    "english taught course is not english learning",
			input:   subjectInput{Subject: SubjectEnglish, Title: "Physics for Engineers", Description: "This course is taught in English.", Topics: []string{"Physics"}},
			matched: false,
		},
		{
			name:      "mit english for bilingual students",
			input:     subjectInput{Subject: SubjectEnglish, Title: "High-Intermediate Academic Communication", Topics: []string{"Communication"}, CourseNumbers: []string{"21G.213"}},
			matched:   true,
			confirmed: true,
		},
		{
			name:      "calculus",
			input:     subjectInput{Subject: SubjectAdvancedMath, Title: "Multivariable Calculus", Topics: []string{"Mathematics"}},
			matched:   true,
			confirmed: true,
		},
		{
			name:      "standalone analysis course",
			input:     subjectInput{Subject: SubjectAdvancedMath, Title: "Analysis I (Fall 2025)"},
			matched:   true,
			confirmed: true,
		},
		{
			name:    "data analysis in business is not advanced math",
			input:   subjectInput{Subject: SubjectAdvancedMath, Title: "Data Analysis in Business"},
			matched: false,
		},
		{
			name:    "data analysis numbered course is not math analysis",
			input:   subjectInput{Subject: SubjectAdvancedMath, Title: "Data Analysis I"},
			matched: false,
		},
		{
			name:    "generic mathematics course is not advanced math",
			input:   subjectInput{Subject: SubjectAdvancedMath, Title: "Introduction to Topology", Topics: []string{"Mathematics"}},
			matched: false,
		},
		{
			name:      "description only match needs review",
			input:     subjectInput{Subject: SubjectAdvancedMath, Title: "Foundations of Engineering", Description: "The course applies linear algebra and calculus to design projects."},
			matched:   true,
			confirmed: false,
		},
		{
			name:      "computer science topic",
			input:     subjectInput{Subject: SubjectComputerScience, Title: "Introduction to Algorithms", Topics: []string{"Computer Science"}},
			matched:   true,
			confirmed: true,
		},
		{
			name:    "writing course is not computer science",
			input:   subjectInput{Subject: SubjectComputerScience, Title: "Writing and Rhetoric", Topics: []string{"Humanities", "Literature"}},
			matched: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			match := classifySubject(test.input)
			if match.Matched != test.matched || (test.matched && match.Confirmed != test.confirmed) {
				t.Fatalf("classifySubject() = matched %v confirmed %v, want matched %v confirmed %v; evidence=%v",
					match.Matched, match.Confirmed, test.matched, test.confirmed, match.Evidence)
			}
		})
	}
}

func TestClassifySubjectRejectsOtherLanguagesForEnglish(t *testing.T) {
	for _, title := range []string{"German for Beginners", "Spanish Conversation", "Writing Science Fiction", "English Literature"} {
		match := classifySubject(subjectInput{Subject: SubjectEnglish, Title: title})
		if match.Matched {
			t.Errorf("%q unexpectedly matched English: %v", title, match.Evidence)
		}
	}
}
