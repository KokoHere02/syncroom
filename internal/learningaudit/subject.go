package learningaudit

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type subjectInput struct {
	Subject       SubjectCode
	Title         string
	Description   string
	Topics        []string
	Keywords      []string
	CourseNumbers []string
}

type subjectMatch struct {
	Matched   bool
	Confirmed bool
	Evidence  []string
}

var subjectRules = map[SubjectCode]struct {
	strongTerms      []string
	topicValues      []string
	descriptionTerm  []string
	excludeTerms     []string
	titlePrefixTerms []string
	wholeWordTerms   []string
}{
	SubjectChinese: {
		strongTerms: []string{
			"语文", "大学语文", "中学语文", "现代汉语", "古代汉语", "汉语言文学",
			"chinese language and literature", "chinese language arts", "chinese literacy",
		},
		topicValues: []string{
			"语文", "现代汉语", "古代汉语", "汉语言文学", "chinese language and literature",
		},
		excludeTerms: []string{
			"chinese as a foreign language", "chinese for beginners", "learn chinese", "mandarin", "hsk",
			"对外汉语", "中文作为外语", "汉语入门",
		},
	},
	SubjectEnglish: {
		strongTerms: []string{
			"english language", "english as a second language", "english as a foreign language",
			"english language learning", "english language teaching", "english grammar",
			"english vocabulary", "english writing", "english speaking", "english listening",
			"english reading", "academic english", "business english", "english communication",
			"english for specific purposes", "english learning", "englisch lernen",
			"englischkurs", "englischunterricht", "英语学习", "英语口语", "英语写作", "英语语法",
			"英语阅读", "英语听力", "大学英语", "高职英语", "英文写作", "英语课程",
			"academic communication", "expository writing for bilingual",
			"writing for science and engineering (els)", "writing for social sciences and architecture (els)",
			"technical writing", "writing and rhetoric",
		},
		wholeWordTerms: []string{"esl", "efl"},
		topicValues: []string{
			"english", "englisch", "english language", "englischunterricht",
		},
		excludeTerms: []string{
			"creative writing", "science fiction", "poetry", "poems", "short stories", "literature",
			"german", "spanish", "french", "japanese", "chinese", "russian",
			"德语", "法语", "西班牙语", "日语", "俄语", "文学",
		},
	},
	SubjectAdvancedMath: {
		strongTerms: []string{
			"single variable calculus", "multivariable calculus", "calculus", "linear algebra",
			"differential equations", "analytic geometry", "real analysis", "complex analysis",
			"mathematical analysis",
			"higher mathematics", "advanced mathematics", "高等数学", "微积分", "线性代数",
			"常微分方程", "偏微分方程", "解析几何", "数学分析", "复变函数",
			"differentialgleichungen", "lineare algebra",
		},
		titlePrefixTerms: []string{"analysis i", "analysis ii", "analysis iii", "analysis iv", "analysis 1", "analysis 2", "analysis 3"},
		topicValues: []string{
			"calculus", "linear algebra", "高等数学", "线性代数",
		},
		descriptionTerm: []string{"calculus", "linear algebra", "微积分", "线性代数"},
	},
	SubjectComputerScience: {
		strongTerms: []string{
			"computer science", "programming", "algorithms", "data structures", "operating systems",
			"database systems", "databases", "computer networks", "software engineering",
			"machine learning", "artificial intelligence", "computer systems", "compilers",
			"distributed systems", "web development", "编程", "算法", "数据结构", "操作系统",
			"数据库", "计算机网络", "软件工程", "机器学习", "人工智能", "计算机科学",
			"informatik", "programmierung", "algorithmen", "datenstrukturen",
		},
		topicValues: []string{
			"computer science", "informatik", "programming & coding", "software design and engineering",
			"algorithms and data structures", "计算机", "计算机科学",
		},
		descriptionTerm: []string{
			"computer science", "programming", "algorithms", "data structures", "programmierung",
			"informatik", "计算机", "编程",
		},
	},
}

func classifySubject(input subjectInput) subjectMatch {
	rule, ok := subjectRules[input.Subject]
	if !ok {
		return subjectMatch{}
	}
	titleTopicsKeywords := strings.Join(append([]string{input.Title}, append(input.Topics, input.Keywords...)...), " | ")
	excluded := containsAny(titleTopicsKeywords, rule.excludeTerms)
	if input.Subject == SubjectEnglish {
		excluded = containsAny(input.Title, rule.excludeTerms)
	}
	if len(excluded) > 0 {
		return subjectMatch{Evidence: prefixEvidence("excluded", excluded)}
	}
	strongMatches := containsAny(titleTopicsKeywords, rule.strongTerms)
	wholeWordMatches := make([]string, 0)
	for _, term := range rule.wholeWordTerms {
		if containsWholeWordPhrase(titleTopicsKeywords, term) {
			wholeWordMatches = append(wholeWordMatches, term)
		}
	}
	titlePrefixMatches := make([]string, 0)
	for _, term := range rule.titlePrefixTerms {
		if hasTitlePrefix(input.Title, term) {
			titlePrefixMatches = append(titlePrefixMatches, term)
		}
	}
	topicMatches := exactTopicMatches(input.Topics, rule.topicValues)
	if len(strongMatches) > 0 || len(wholeWordMatches) > 0 || len(titlePrefixMatches) > 0 || len(topicMatches) > 0 {
		evidence := make([]string, 0, len(strongMatches)+len(wholeWordMatches)+len(titlePrefixMatches)+len(topicMatches))
		evidence = append(evidence, prefixEvidence("title_or_topic", strongMatches)...)
		evidence = append(evidence, prefixEvidence("whole_word", wholeWordMatches)...)
		evidence = append(evidence, prefixEvidence("title_prefix", titlePrefixMatches)...)
		evidence = append(evidence, prefixEvidence("topic", topicMatches)...)
		if input.Subject == SubjectAdvancedMath {
			for _, number := range input.CourseNumbers {
				normalizedNumber := normalized(number)
				if strings.HasPrefix(normalizedNumber, "18.01") ||
					strings.HasPrefix(normalizedNumber, "18.02") ||
					strings.HasPrefix(normalizedNumber, "18.06") {
					evidence = append(evidence, "course_number:"+number)
				}
			}
		}
		if input.Subject == SubjectEnglish {
			for _, number := range input.CourseNumbers {
				if strings.HasPrefix(strings.ToUpper(number), "21G.2") {
					evidence = append(evidence, "course_number:"+number)
				}
			}
		}
		return subjectMatch{Matched: true, Confirmed: true, Evidence: uniqueText(evidence)}
	}
	if input.Subject != SubjectEnglish && len(input.Description) > 0 && len(rule.descriptionTerm) > 0 {
		descriptionMatches := containsAny(input.Description, rule.descriptionTerm)
		if len(descriptionMatches) > 0 {
			return subjectMatch{
				Matched:   true,
				Confirmed: false,
				Evidence:  prefixEvidence("description_only", descriptionMatches),
			}
		}
	}
	return subjectMatch{Evidence: prefixEvidence("non_matching_subject", excluded)}
}

func containsWholeWordPhrase(text, phrase string) bool {
	text = normalized(text)
	phrase = normalized(phrase)
	if phrase == "" || len(phrase) > len(text) {
		return false
	}
	for offset := 0; offset <= len(text)-len(phrase); {
		index := strings.Index(text[offset:], phrase)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(phrase)
		if hasWordBoundaryBefore(text, start) && hasWordBoundaryAfter(text, end) {
			return true
		}
		offset = end
	}
	return false
}

func hasTitlePrefix(title, phrase string) bool {
	title = normalized(title)
	phrase = normalized(phrase)
	if phrase == "" || !strings.HasPrefix(title, phrase) {
		return false
	}
	return hasWordBoundaryAfter(title, len(phrase))
}

func hasWordBoundaryBefore(text string, index int) bool {
	if index <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:index])
	return !isASCIIWordRune(r)
}

func hasWordBoundaryAfter(text string, index int) bool {
	if index >= len(text) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[index:])
	return !isASCIIWordRune(r)
}

func isASCIIWordRune(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func exactTopicMatches(topics, allowed []string) []string {
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, value := range allowed {
		allowedSet[normalized(value)] = struct{}{}
	}
	var matches []string
	for _, topic := range topics {
		if _, ok := allowedSet[normalized(topic)]; ok {
			matches = append(matches, topic)
		}
	}
	return uniqueText(matches)
}

func prefixEvidence(prefix string, values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, prefix+":"+value)
	}
	return result
}
