package httpapi

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlaybackSessionOptions(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/playback-resources/id/session",
		strings.NewReader(`{"room_id":"room-1","personal":true,"review":true}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	roomID, personal, review, ok := playbackSessionOptions(response, request)
	if !ok || roomID != "room-1" || !personal || !review {
		t.Fatalf("options = %q %v %v %v, response = %d %s", roomID, personal, review, ok, response.Code, response.Body.String())
	}
	query := httptest.NewRequest(http.MethodPost, "/api/v1/playback-resources/id/session?review=1&room_id=room-2", nil)
	roomID, personal, review, ok = playbackSessionOptions(httptest.NewRecorder(), query)
	if !ok || roomID != "room-2" || personal || !review {
		t.Fatalf("query options = %q %v %v %v", roomID, personal, review, ok)
	}
}

func TestPlaybackErrorMapsMissingAccessToNotFound(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/playback-resources/id/session", nil)
	response := httptest.NewRecorder()
	sendPlaybackError(response, request, sql.ErrNoRows)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"NOT_FOUND"`) {
		t.Fatalf("body = %s", response.Body.String())
	}
}
