package learningaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

type SourceBatch struct {
	Candidates []Candidate
	Notes      []string
	Error      string
}

type Source interface {
	Name() string
	Collect(ctx context.Context, specs []SubjectSpec, limit int) SourceBatch
}

func decodeJSONBody(response *http.Response, maxBytes int64, target any) error {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > maxBytes {
		return fmt.Errorf("response exceeds %d bytes", maxBytes)
	}
	return json.Unmarshal(body, target)
}
