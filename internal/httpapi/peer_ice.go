package httpapi

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"os"
	"strconv"
	"time"
)

// TURN REST credentials expire and are scoped to the signed-in participant.
func peerICE(user string) []map[string]string {
	stun, ok := os.LookupEnv("P2P_STUN_URL")
	if !ok {
		stun = "stun:stun.l.google.com:19302"
	}
	servers := []map[string]string{}
	if stun != "" {
		servers = append(servers, map[string]string{"urls": stun})
	}
	url, secret := os.Getenv("P2P_TURN_URL"), os.Getenv("P2P_TURN_SECRET")
	if url != "" && secret != "" {
		username := strconv.FormatInt(time.Now().Add(12*time.Hour).Unix(), 10) + ":" + user
		mac := hmac.New(sha1.New, []byte(secret))
		mac.Write([]byte(username))
		servers = append(servers, map[string]string{"urls": url, "username": username, "credential": base64.StdEncoding.EncodeToString(mac.Sum(nil))})
	}
	return servers
}
