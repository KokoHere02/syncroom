package learningaudit

import (
	"context"
	"time"
)

type Service struct {
	sources []Source
	now     func() time.Time
}

func NewService(sources ...Source) *Service {
	return &Service{sources: sources, now: time.Now}
}

func (s *Service) Run(ctx context.Context, limit int) Report {
	report := Report{
		GeneratedAt:  s.now().UTC().Format(time.RFC3339),
		SubjectSpecs: append([]SubjectSpec(nil), SubjectSpecs...),
		Sources:      make([]SourceSummary, 0, len(s.sources)),
		Subjects:     make([]SubjectSummary, 0, len(SubjectSpecs)),
		Candidates:   make([]Candidate, 0, limit*len(s.sources)*len(SubjectSpecs)),
	}
	for _, source := range s.sources {
		batch := source.Collect(ctx, SubjectSpecs, limit)
		summary := SourceSummary{
			Provider: source.Name(),
			Notes:    uniqueText(batch.Notes),
			Error:    batch.Error,
		}
		for _, candidate := range batch.Candidates {
			report.Candidates = append(report.Candidates, candidate)
			summary.Evaluated++
			switch candidate.Decision {
			case DecisionShortlist:
				summary.Shortlisted++
			case DecisionNeedsReview:
				summary.NeedsReview++
			default:
				summary.Rejected++
			}
		}
		report.Sources = append(report.Sources, summary)
	}
	for _, spec := range SubjectSpecs {
		summary := SubjectSummary{Code: spec.Code, Label: spec.Label}
		for _, candidate := range report.Candidates {
			if candidate.Subject != spec.Code {
				continue
			}
			summary.Evaluated++
			switch candidate.Decision {
			case DecisionShortlist:
				summary.Shortlisted++
			case DecisionNeedsReview:
				summary.NeedsReview++
			default:
				summary.Rejected++
			}
		}
		report.Subjects = append(report.Subjects, summary)
	}
	return report
}
