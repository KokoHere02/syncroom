package auth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"

	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	pnvs "github.com/alibabacloud-go/dypnsapi-20170525/v2/client"
	"github.com/alibabacloud-go/tea/tea"
)

func deliverCode(ctx context.Context, method, to, purpose, code string) error {
	if method == "email" {
		return sendEmail(ctx, to, purpose, code)
	}
	key, secret := os.Getenv("ALIBABA_CLOUD_ACCESS_KEY_ID"), os.Getenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET")
	sign, template := os.Getenv("ALIYUN_PNVS_SIGN_NAME"), os.Getenv("ALIYUN_PNVS_TEMPLATE_CODE")
	if key == "" || secret == "" || sign == "" || template == "" {
		return ErrDelivery
	}
	client, err := pnvs.NewClient(&openapi.Config{AccessKeyId: &key, AccessKeySecret: &secret, Endpoint: tea.String(os.Getenv("ALIYUN_PNVS_ENDPOINT")), ConnectTimeout: tea.Int(3000), ReadTimeout: tea.Int(5000)})
	if err != nil {
		return err
	}
	params, err := json.Marshal(map[string]string{"code": code, "min": "5"})
	if err != nil {
		return err
	}
	request := new(pnvs.SendSmsVerifyCodeRequest).SetPhoneNumber(strings.TrimPrefix(to, "+86")).SetCountryCode("86").SetSignName(sign).SetTemplateCode(template).SetTemplateParam(string(params)).SetValidTime(300)
	if scheme := os.Getenv("ALIYUN_PNVS_SCHEME_NAME"); scheme != "" {
		request.SetSchemeName(scheme)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := client.SendSmsVerifyCode(request)
	if err != nil || result == nil || result.Body == nil || tea.StringValue(result.Body.Code) != "OK" || !tea.BoolValue(result.Body.Success) {
		return ErrDelivery
	}
	return nil
}

func sendEmail(ctx context.Context, to, purpose, code string) error {
	action := "登录"
	if purpose == "register" {
		action = "注册"
	}
	return sendMail(ctx, to, "同幕共学 · "+action+"验证码", fmt.Sprintf("你的%s验证码是 %s，5 分钟内有效。", action, code))
}

func sendMail(ctx context.Context, to, subject, body string) error {
	host, port, security := os.Getenv("SMTP_HOST"), os.Getenv("SMTP_PORT"), strings.ToLower(os.Getenv("SMTP_SECURITY"))
	from, err := mail.ParseAddress(os.Getenv("SMTP_FROM"))
	if err != nil || host == "" || (security != "tls" && security != "starttls") {
		return ErrDelivery
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(7 * time.Second)); err != nil {
		return err
	}
	settings := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if security == "tls" {
		conn = tls.Client(conn, settings)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if security == "starttls" {
		if err = client.StartTLS(settings); err != nil {
			return err
		}
	}
	if user := os.Getenv("SMTP_USERNAME"); user != "" {
		if err = client.Auth(smtp.PlainAuth("", user, os.Getenv("SMTP_PASSWORD"), host)); err != nil {
			return err
		}
	}
	if err = client.Mail(from.Address); err != nil {
		return err
	}
	if err = client.Rcpt(to); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	title := mime.BEncoding.Encode("UTF-8", subject)
	_, err = fmt.Fprintf(writer, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", from.String(), to, title, body)
	if err != nil {
		return err
	}
	return writer.Close()
}
