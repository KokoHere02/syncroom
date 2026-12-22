package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"syncroom/internal/learningaudit"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	flags := flag.NewFlagSet("learning-audit", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	providerName := flags.String("provider", "all", "数据源：all、mit、oersi")
	limit := flags.Int("limit", 20, "每个学科最多保留的候选数量")
	outDir := flags.String("out", "md/learning-pilot", "试接清单输出目录")
	timeout := flags.Duration("timeout", 25*time.Second, "单个上游 HTTP 请求超时时间")
	mitBaseURL := flags.String("mit-url", "https://api.learn.mit.edu", "MIT Learn API 根地址")
	oersiBaseURL := flags.String("oersi-url", "https://oersi.org/api/search/oer_data", "OERSI 索引根地址")
	userAgent := flags.String("user-agent", "SyncroomLearningAudit/1.0 (education metadata audit)", "OERSI 请求 User-Agent")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *limit < 1 || *limit > 100 {
		fmt.Fprintln(os.Stderr, "-limit 必须在 1 到 100 之间")
		return 2
	}
	if *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "-timeout 必须大于 0")
		return 2
	}

	sources, err := selectedSources(strings.TrimSpace(*providerName), *mitBaseURL, *oersiBaseURL, *userAgent, *timeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report := learningaudit.NewService(sources...).Run(ctx, *limit)
	if err := learningaudit.WriteReport(*outDir, report); err != nil {
		fmt.Fprintf(os.Stderr, "写入试接清单失败：%v\n", err)
		return 1
	}

	failedSources := 0
	for _, source := range report.Sources {
		if source.Error != "" {
			failedSources++
			fmt.Fprintf(os.Stderr, "%s 部分或全部失败：%s\n", source.Provider, source.Error)
		}
		fmt.Fprintf(
			os.Stdout,
			"%s：评估 %d，初筛通过 %d，待复核 %d，剔除 %d\n",
			source.Provider,
			source.Evaluated,
			source.Shortlisted,
			source.NeedsReview,
			source.Rejected,
		)
	}
	for _, subject := range report.Subjects {
		fmt.Fprintf(
			os.Stdout,
			"  %s：评估 %d，初筛通过 %d，待复核 %d，剔除 %d\n",
			subject.Label,
			subject.Evaluated,
			subject.Shortlisted,
			subject.NeedsReview,
			subject.Rejected,
		)
	}
	fmt.Fprintf(os.Stdout, "清单已写入 %s\n", filepath.Clean(*outDir))
	if failedSources == len(report.Sources) {
		return 1
	}
	return 0
}

func selectedSources(provider, mitBaseURL, oersiBaseURL, userAgent string, timeout time.Duration) ([]learningaudit.Source, error) {
	switch provider {
	case "all":
		return []learningaudit.Source{
			learningaudit.NewMITProvider(mitBaseURL, learningaudit.NewHTTPClient(timeout)),
			learningaudit.NewOERSIProvider(oersiBaseURL, userAgent, learningaudit.NewHTTPClient(timeout)),
		}, nil
	case "mit", "mit_learn":
		return []learningaudit.Source{
			learningaudit.NewMITProvider(mitBaseURL, learningaudit.NewHTTPClient(timeout)),
		}, nil
	case "oersi":
		return []learningaudit.Source{
			learningaudit.NewOERSIProvider(oersiBaseURL, userAgent, learningaudit.NewHTTPClient(timeout)),
		}, nil
	default:
		return nil, fmt.Errorf("-provider 只支持 all、mit 或 oersi")
	}
}
