package learningaudit

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	JSONFilename      = "learning-pilot.json"
	ReviewCSVFilename = "learning-pilot-review.csv"
	MarkdownFilename  = "learning-pilot.md"
)

func WriteReport(outDir string, report Report) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(outDir, JSONFilename), report); err != nil {
		return err
	}
	if err := writeReviewCSV(filepath.Join(outDir, ReviewCSVFilename), report.Candidates); err != nil {
		return err
	}
	return writeMarkdown(filepath.Join(outDir, MarkdownFilename), report)
}

func writeJSON(path string, report Report) error {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return os.WriteFile(path, encoded, 0o644)
}

var reviewCSVHeader = []string{
	"provider",
	"external_id",
	"subject",
	"machine_decision",
	"title",
	"resource_type",
	"organization",
	"free_status",
	"license_code",
	"license_url",
	"video_status",
	"video_sample_count",
	"video_sample_url",
	"video_embed_url",
	"has_cover",
	"url",
	"image_url",
	"topics",
	"evidence",
	"issues",
	"review_notes",
	"bundle_hash",
	"review_decision",
	"reviewer_note",
	"description",
}

func writeReviewCSV(path string, candidates []Candidate) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := bufio.NewWriter(file)
	if _, err := writer.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	csvWriter := csv.NewWriter(writer)
	if err := csvWriter.Write(reviewCSVHeader); err != nil {
		return err
	}
	for _, candidate := range candidates {
		hasCover := "no"
		if validHTTPSURL(candidate.ImageURL) {
			hasCover = "yes"
		}
		row := []string{
			candidate.Provider,
			candidate.ExternalID,
			string(candidate.Subject),
			string(candidate.Decision),
			candidate.Title,
			candidate.ResourceType,
			candidate.Organization,
			candidate.FreeStatus,
			candidate.LicenseCode,
			candidate.LicenseURL,
			candidate.VideoStatus,
			strconv.Itoa(candidate.VideoSampleCount),
			candidate.VideoSampleURL,
			candidate.VideoEmbedURL,
			hasCover,
			candidate.URL,
			candidate.ImageURL,
			strings.Join(candidate.Topics, " | "),
			strings.Join(candidate.Evidence, " | "),
			strings.Join(candidate.Issues, " | "),
			strings.Join(candidate.ReviewNotes, " | "),
			candidate.BundleHash,
			"",
			"",
			candidate.Description,
		}
		if err := csvWriter.Write(row); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	if err := csvWriter.Error(); err != nil {
		return err
	}
	return writer.Flush()
}

func writeMarkdown(path string, report Report) error {
	var builder strings.Builder
	builder.WriteString("# 同幕学习资源试接清单\n\n")
	builder.WriteString("生成时间：")
	builder.WriteString(report.GeneratedAt)
	builder.WriteString("\n\n")
	builder.WriteString("本清单只做试接核验，不写入正式数据库，不代表资源已经发布或具有可转存视频。\n\n")

	builder.WriteString("## 来源状态\n\n")
	builder.WriteString("| 来源 | 已评估 | 机器初筛通过 | 待复核 | 已剔除 | 错误 |\n")
	builder.WriteString("| --- | ---: | ---: | ---: | ---: | --- |\n")
	for _, source := range report.Sources {
		fmt.Fprintf(
			&builder,
			"| %s | %d | %d | %d | %d | %s |\n",
			mdCell(source.Provider),
			source.Evaluated,
			source.Shortlisted,
			source.NeedsReview,
			source.Rejected,
			mdCell(source.Error),
		)
	}

	builder.WriteString("\n## 学科统计\n\n")
	builder.WriteString("| 学科 | 已评估 | 机器初筛通过 | 待复核 | 已剔除 |\n")
	builder.WriteString("| --- | ---: | ---: | ---: | ---: |\n")
	for _, subject := range report.Subjects {
		fmt.Fprintf(
			&builder,
			"| %s | %d | %d | %d | %d |\n",
			mdCell(subject.Label),
			subject.Evaluated,
			subject.Shortlisted,
			subject.NeedsReview,
			subject.Rejected,
		)
	}

	builder.WriteString("\n## 机器初筛通过\n\n")
	shortlisted := 0
	for _, candidate := range report.Candidates {
		if candidate.Decision != DecisionShortlist {
			continue
		}
		if shortlisted == 0 {
			builder.WriteString("| 学科 | 来源 | 课程 | 资源类型 | 视频证据 | 许可 | 链接 |\n")
			builder.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
		}
		shortlisted++
		fmt.Fprintf(
			&builder,
			"| %s | %s | %s | %s | %s | %s | %s |\n",
			mdCell(subjectLabel(candidate.Subject)),
			mdCell(candidate.Provider),
			mdCell(candidate.Title),
			mdCell(candidate.ResourceType),
			mdCell(videoEvidence(candidate)),
			mdCell(candidate.LicenseCode),
			mdLink(candidate.URL),
		)
	}
	if shortlisted == 0 {
		builder.WriteString("本次没有资源通过全部机器校验。\n")
	}

	builder.WriteString("\n## 说明与覆盖缺口\n\n")
	noteCount := 0
	for _, source := range report.Sources {
		if source.Error != "" {
			noteCount++
			fmt.Fprintf(&builder, "- %s 接入失败：%s\n", source.Provider, sanitizeLine(source.Error))
		}
		for _, note := range source.Notes {
			noteCount++
			fmt.Fprintf(&builder, "- %s：%s\n", source.Provider, sanitizeLine(note))
		}
	}
	if noteCount == 0 {
		builder.WriteString("- 本次没有额外说明。\n")
	}

	builder.WriteString("\n## 人工复核\n\n")
	builder.WriteString("- 打开 `")
	builder.WriteString(ReviewCSVFilename)
	builder.WriteString("`，填写 `review_decision` 和 `reviewer_note`。\n")
	builder.WriteString("- `shortlist` 只表示课程类型、学科、视频证据、许可和同记录封面通过了机器检查，仍需回源核对具体许可和视频文件。\n")
	builder.WriteString("- `rejected` 条目保留在清单中用于说明覆盖缺口，不进入后续正式导入。\n")

	return os.WriteFile(path, []byte(builder.String()), 0o644)
}

func videoEvidence(candidate Candidate) string {
	parts := []string{candidate.VideoStatus}
	if candidate.VideoSampleCount > 0 {
		parts = append(parts, "样本视频数 "+strconv.Itoa(candidate.VideoSampleCount))
	}
	if candidate.VideoAccess != "" {
		parts = append(parts, candidate.VideoAccess)
	}
	return strings.Join(parts, " · ")
}

func mdCell(value string) string {
	value = sanitizeLine(value)
	value = strings.ReplaceAll(value, "|", `\|`)
	if value == "" {
		return "—"
	}
	return value
}

func mdLink(raw string) string {
	if !validHTTPSURL(raw) {
		return "—"
	}
	return "[打开](" + strings.ReplaceAll(raw, ")", "%29") + ")"
}

func sanitizeLine(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.TrimSpace(value)
}
