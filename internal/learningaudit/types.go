package learningaudit

type SubjectCode string

const (
	SubjectChinese         SubjectCode = "chinese"
	SubjectEnglish         SubjectCode = "english"
	SubjectAdvancedMath    SubjectCode = "advanced_math"
	SubjectComputerScience SubjectCode = "computer_science"
)

type SubjectSpec struct {
	Code        SubjectCode `json:"code"`
	Label       string      `json:"label"`
	Description string      `json:"description"`
}

var SubjectSpecs = []SubjectSpec{
	{
		Code:        SubjectAdvancedMath,
		Label:       "高等数学",
		Description: "微积分、线性代数、微分方程、解析几何、数学分析等大学数学基础课程",
	},
	{
		Code:        SubjectComputerScience,
		Label:       "计算机",
		Description: "编程、算法、数据结构、操作系统、数据库、网络、软件工程与人工智能",
	},
	{
		Code:        SubjectEnglish,
		Label:       "英语",
		Description: "英语语言、学术英语、英语写作与沟通课程，不把英语授课课程当成英语课",
	},
	{
		Code:        SubjectChinese,
		Label:       "语文",
		Description: "面向中文母语者的语文、现代汉语、古代汉语和汉语言文学课程",
	},
}

type Decision string

const (
	DecisionShortlist   Decision = "shortlist"
	DecisionNeedsReview Decision = "needs_review"
	DecisionRejected    Decision = "rejected"
)

type Candidate struct {
	Provider         string      `json:"provider"`
	ExternalID       string      `json:"external_id"`
	Subject          SubjectCode `json:"subject"`
	Decision         Decision    `json:"decision"`
	Title            string      `json:"title"`
	Description      string      `json:"description"`
	URL              string      `json:"url"`
	ImageURL         string      `json:"image_url,omitempty"`
	ResourceType     string      `json:"resource_type"`
	Organization     string      `json:"organization,omitempty"`
	Language         string      `json:"language,omitempty"`
	FreeStatus       string      `json:"free_status"`
	LicenseCode      string      `json:"license_code,omitempty"`
	LicenseURL       string      `json:"license_url,omitempty"`
	VideoStatus      string      `json:"video_status"`
	VideoSampleCount int         `json:"video_sample_count"`
	VideoSampleURL   string      `json:"video_sample_url,omitempty"`
	VideoEmbedURL    string      `json:"video_embed_url,omitempty"`
	VideoAccess      string      `json:"video_access"`
	Topics           []string    `json:"topics,omitempty"`
	Evidence         []string    `json:"evidence,omitempty"`
	Issues           []string    `json:"issues,omitempty"`
	ReviewNotes      []string    `json:"review_notes,omitempty"`
	BundleHash       string      `json:"bundle_hash"`
	FetchedAt        string      `json:"fetched_at"`
}

type SourceSummary struct {
	Provider    string   `json:"provider"`
	Evaluated   int      `json:"evaluated"`
	Shortlisted int      `json:"shortlisted"`
	NeedsReview int      `json:"needs_review"`
	Rejected    int      `json:"rejected"`
	Error       string   `json:"error,omitempty"`
	Notes       []string `json:"notes,omitempty"`
}

type SubjectSummary struct {
	Code        SubjectCode `json:"code"`
	Label       string      `json:"label"`
	Evaluated   int         `json:"evaluated"`
	Shortlisted int         `json:"shortlisted"`
	NeedsReview int         `json:"needs_review"`
	Rejected    int         `json:"rejected"`
}

type Report struct {
	GeneratedAt  string           `json:"generated_at"`
	SubjectSpecs []SubjectSpec    `json:"subject_specs"`
	Sources      []SourceSummary  `json:"sources"`
	Subjects     []SubjectSummary `json:"subjects"`
	Candidates   []Candidate      `json:"candidates"`
}

func subjectLabel(code SubjectCode) string {
	for _, spec := range SubjectSpecs {
		if spec.Code == code {
			return spec.Label
		}
	}
	return string(code)
}
