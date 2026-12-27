package bilibili

import "errors"

const (
	KindConfig      = "config"
	KindInvalid     = "invalid"
	KindUnsupported = "unsupported"
	KindQuota       = "quota"
	KindUpstream    = "upstream"
	KindTimeout     = "timeout"
	KindBusy        = "busy"
)

type Error struct {
	Kind    string
	Code    string
	Message string
	Status  int
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func newError(kind, code, message string, status int) error {
	return &Error{Kind: kind, Code: code, Message: message, Status: status}
}

func ConfigError(message string) error {
	if message == "" {
		message = "哔哩哔哩解析服务尚未配置，请联系管理员"
	}
	return newError(KindConfig, "BILIBILI_NOT_CONFIGURED", message, 503)
}

func invalidURL(message string) error {
	if message == "" {
		message = "请粘贴有效的哔哩哔哩视频链接或 BV 号"
	}
	return newError(KindInvalid, "BILIBILI_URL_INVALID", message, 400)
}

func unsupported(message string) error {
	if message == "" {
		message = "当前视频没有接口可用的单文件 MP4 或 HLS 地址"
	}
	return newError(KindUnsupported, "BILIBILI_MEDIA_UNSUPPORTED", message, 422)
}

func MediaUnsupported(message string) error {
	return unsupported(message)
}

func AsError(err error) (*Error, bool) {
	var target *Error
	return target, errors.As(err, &target)
}
