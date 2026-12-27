package bilibili

type Part struct {
	Page       int    `json:"page"`
	Title      string `json:"title"`
	DurationMS int64  `json:"duration_ms"`
}

type Episode struct {
	BVID       string `json:"bvid"`
	Page       int    `json:"page"`
	Title      string `json:"title"`
	VideoTitle string `json:"video_title,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Author     string `json:"author,omitempty"`
	CoverURL   string `json:"cover_url,omitempty"`
}

type VideoMetadata struct {
	BVID            string    `json:"bvid"`
	Title           string    `json:"title"`
	Description     string    `json:"description"`
	Author          string    `json:"author"`
	CoverURL        string    `json:"cover_url"`
	DurationMS      int64     `json:"duration_ms"`
	Parts           []Part    `json:"parts"`
	CollectionTitle string    `json:"collection_title,omitempty"`
	Episodes        []Episode `json:"episodes"`
}

type SearchItem struct {
	BVID        string `json:"bvid"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Author      string `json:"author"`
	CoverURL    string `json:"cover_url"`
	DurationMS  int64  `json:"duration_ms"`
	PartCount   int    `json:"part_count"`
	Parts       []Part `json:"parts,omitempty"`
	Index       int    `json:"index,omitempty"`
	Type        string `json:"type,omitempty"`
}

type SearchPage struct {
	Items   []SearchItem `json:"items"`
	Page    int          `json:"page"`
	HasMore bool         `json:"has_more"`
	Total   int          `json:"total"`
}

type ResolvedMedia struct {
	BVID            string `json:"bvid"`
	Page            int    `json:"page"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Author          string `json:"author"`
	CoverURL        string `json:"cover_url"`
	DurationMS      int64  `json:"duration_ms"`
	Parts           []Part `json:"parts"`
	Delivery        string `json:"delivery"`
	URL             string `json:"url"`
	QualityLabel    string `json:"quality_label"`
	ExpiresAtMS     int64  `json:"expires_at_ms"`
	HeadersRequired bool   `json:"headers_required"`
}

type Reference struct {
	BVID string
	Page int
}

type PlaybackLocator struct {
	BVID string
	Page int
}

type Verification struct {
	Delivery     string
	DurationMS   int64
	QualityLabel string
}

const (
	DeliveryMP4 = "mp4"
	DeliveryHLS = "hls"
)
