package catalog

import (
	"sync"
	"unicode"

	"github.com/longbridgeapp/opencc"
)

var simplifiedChineseConverter struct {
	once      sync.Once
	converter *opencc.OpenCC
}

func toSimplifiedChinese(value string) string {
	if value == "" || !containsHan(value) {
		return value
	}
	simplifiedChineseConverter.once.Do(func() {
		simplifiedChineseConverter.converter, _ = opencc.New("t2s")
	})
	if simplifiedChineseConverter.converter == nil {
		return value
	}
	converted, err := simplifiedChineseConverter.converter.Convert(value)
	if err != nil || converted == "" {
		return value
	}
	return converted
}

func containsHan(value string) bool {
	for _, char := range value {
		if unicode.Is(unicode.Han, char) {
			return true
		}
	}
	return false
}
