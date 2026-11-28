package conn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/xcc3641/hachi/pkg/api"
)

// ErrNotHachi is a 2xx answer without X-Hachi: 1: something answered,
// but not a hachi server.
var ErrNotHachi = errors.New("the server is not hachi")

// ErrNotConnected is a request made without a device token.
var ErrNotConnected = errors.New("not paired")

// Kind is what went wrong with a request, for what the UI does next.
type Kind int

const (
	KindNone         Kind = iota
	KindCanceled          // the caller canceled: say nothing
	KindOffline           // no answer: DNS, refused, TLS, timeout, no network
	KindUnauthorized      // the token is gone: back to the pair page
	KindNotHachi          // something answered, but not hachi
	KindServer            // the server, or the edge in front of it, failed
	KindRequest           // the server refused this request (4xx but 401)
)

func (k Kind) String() string {
	return [...]string{"none", "canceled", "offline", "unauthorized", "not_hachi", "server", "request"}[k]
}

// Classify sorts an error of pkg/api/client, or of the transport under
// it.
func Classify(err error) Kind {
	if err == nil {
		return KindNone
	}
	if errors.Is(err, context.Canceled) {
		return KindCanceled
	}
	if errors.Is(err, ErrNotHachi) {
		return KindNotHachi
	}
	if errors.Is(err, ErrNotConnected) {
		return KindUnauthorized
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		switch {
		case ae.Edge && (ae.Status == 502 || ae.Status == 503 || ae.Status == 504 || ae.Status >= 520):
			// A proxy (Cloudflare) in front of a hachi that does not answer.
			return KindServer
		case ae.Edge:
			// Anything else without X-Hachi: 1 is not the server's
			// judgment (wire.md §0): something else answered.
			return KindNotHachi
		case ae.Code == api.CodeUnauthorized:
			return KindUnauthorized
		case ae.Status >= 500:
			return KindServer
		default:
			return KindRequest
		}
	}
	if netReason(err) != "" {
		return KindOffline
	}
	return KindServer
}

// netReason says, in a sentence, why the transport failed, or "" when
// err is not a transport failure.
func netReason(err error) string {
	var dns *net.DNSError
	var unknownCA x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var ne net.Error
	switch {
	case errors.As(err, &dns):
		if dns.IsNotFound {
			return fmt.Sprintf("找不到服务器 %s：域名解析失败，检查地址拼写", dns.Name)
		}
		return "域名解析失败：检查网络或 DNS 设置"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "服务器拒绝连接：端口不对，或 hachi 没在运行"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "网络不可达：检查网络连接"
	case errors.As(err, &record), strings.Contains(err.Error(), "gave HTTP response to HTTPS client"):
		return "TLS 握手失败：对方不是 HTTPS，本机地址试试 http://"
	case errors.As(err, &unknownCA), errors.As(err, &hostErr), errors.As(err, &certInvalid), errors.As(err, &verify):
		return "TLS 证书校验失败：证书不受信任、过期或和域名不符"
	case errors.Is(err, context.DeadlineExceeded):
		return "连接超时：服务器没有回应"
	case errors.As(err, &ne) && ne.Timeout():
		return "连接超时：服务器没有回应"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "连接被中断：服务器或代理提前断开了连接"
	case errors.As(err, &ne):
		return "连不上服务器：" + ne.Error()
	}
	return ""
}

// codeText is the sentence for each error code of wire.md §1.
var codeText = map[api.ErrorCode]string{
	api.CodeBadBatch:         "数据格式不对",
	api.CodeInvalidKey:       "key 不存在",
	api.CodeProjectDisabled:  "项目或 key 已停用",
	api.CodeTooLarge:         "请求太大，缩小范围再试",
	api.CodeRateLimited:      "请求太频繁，稍后再试",
	api.CodeSpoolFull:        "服务端磁盘队列已满，稍后再试",
	api.CodeUnauthorized:     "这台设备的凭据已失效（可能已被吊销），需要重新配对",
	api.CodeForbidden:        "没有权限：这台设备的角色或项目范围不含这项操作",
	api.CodeNotFound:         "找不到这个对象，可能已被删除",
	api.CodeMethodNotAllowed: "服务端不支持这个操作，控制台和服务端版本可能不一致",
	api.CodeInvalidRequest:   "请求参数不对",
	api.CodeConflict:         "和已有的对象冲突（名字或前缀已被占用）",
	api.CodePairCodeInvalid:  "配对码无效、已用过或已过期（10 分钟内有效，只能用一次）",
	api.CodeQueryFailed:      "查询被拒绝",
	api.CodeQueryTimeout:     "查询超过 30 秒，缩小时间范围再试",
	api.CodeQueryTooLarge:    "查询太大（超过内存或扫描上限），缩小范围再试",
	api.CodeInternal:         "服务端出错了",
	api.CodeUnavailable:      "服务端的数据库暂时不可用，稍后再试",
}

// Message turns any error of a request into a sentence for the user.
// Unknown codes fall back to their HTTP status class.
func Message(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "已取消"
	}
	if errors.Is(err, ErrNotHachi) {
		return "这个地址上的服务不是 hachi：检查地址和端口"
	}
	if errors.Is(err, ErrNotConnected) {
		return "还没有连接服务器"
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		if ae.Edge {
			switch Classify(err) {
			case KindNotHachi:
				return fmt.Sprintf("这个地址上回应的不是 hachi（HTTP %d，没有 X-Hachi 头）：检查地址和端口", ae.Status)
			default:
				return fmt.Sprintf("服务器前面的代理返回了 HTTP %d：hachi 可能没在运行", ae.Status)
			}
		}
		s, ok := codeText[ae.Code]
		if !ok {
			switch {
			case ae.Status >= 500:
				s = "服务端出错了"
			case ae.Status >= 400:
				s = "请求被服务端拒绝"
			default:
				s = "服务端返回了意外的结果"
			}
		}
		if ae.Code == api.CodeRateLimited && ae.RetryAfter > 0 {
			s = fmt.Sprintf("请求太频繁，%d 秒后再试", int(ae.RetryAfter.Seconds()+0.5))
		}
		return s
	}
	if r := netReason(err); r != "" {
		return r
	}
	return "出错了：" + err.Error()
}

// Detail is the server's own message of an *api.Error, for a muted line
// under Message; "" otherwise.
func Detail(err error) string {
	var ae *api.Error
	if errors.As(err, &ae) && !ae.Edge && ae.Message != "" {
		return fmt.Sprintf("%s · %s", ae.Code, ae.Message)
	}
	return ""
}
