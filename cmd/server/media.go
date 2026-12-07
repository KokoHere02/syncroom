package main

import (
	"database/sql"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"

	"syncroom/internal/catalog"
	"syncroom/internal/storage"
)

func configuredFileLimit() (int64, error) {
	limit := int64(20 << 30)
	if raw := os.Getenv("MEDIA_MAX_BYTES"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 || n > catalog.PartSize*10000 {
			return 0, errors.New("invalid MEDIA_MAX_BYTES")
		}
		limit = n
	}
	return limit, nil
}
func mediaService(db *sql.DB, limit int64) (*catalog.Service, error) {
	bucket, region := os.Getenv("COS_BUCKET"), os.Getenv("COS_REGION")
	id, secret := os.Getenv("COS_SECRET_ID"), os.Getenv("COS_SECRET_KEY")
	if bucket == "" && region == "" && id == "" && secret == "" {
		return nil, nil
	}
	label := regexp.MustCompile("^[a-z0-9][a-z0-9-]*$")
	if !label.MatchString(bucket) || !label.MatchString(region) || id == "" || secret == "" {
		return nil, errors.New("complete COS_BUCKET, COS_REGION, COS_SECRET_ID and COS_SECRET_KEY in .env")
	}
	probe := os.Getenv("MEDIA_FFPROBE")
	if probe == "" {
		probe = "ffprobe"
	}
	store, err := storage.New(bucket, region, id, secret, os.Getenv("COS_MEDIA_ORIGIN"), probe)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, nil
	}
	return catalog.New(db, store, limit, strings.TrimSpace(os.Getenv("COS_SAMPLE_KEY"))), nil
}
