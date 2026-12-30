package model

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// linkedClips have the mark @ in the place of the link.
var linkedClips = map[Protocol]string{
	ProtocolChat:      chatWith(`{"type":"video_url","video_url":{"url":"@"}}`),
	ProtocolMessages:  messagesWith(`{"type":"video","source":{"type":"url","url":"@"}}`),
	ProtocolGemini:    geminiWith(`{"fileData":{"mimeType":"video/mp4","fileUri":"@"}}`),
	ProtocolResponses: responsesWith(`{"type":"input_video","video_url":"@"}`),
}

// A link to a clip goes to a supplier, so it is public or it is refused. What
// this gateway itself may reach says nothing about that.
func TestLinksOfClipsArePublic(t *testing.T) {
	public := []string{
		"https://example.com/v.mp4", "HTTP://Example.com:8080/v.mp4", "https://example.com./v.mp4", "https://8.8.8.8/v.mp4",
		"https://bucket.s3.us-east-1.amazonaws.com/v.mp4?X-Amz-Signature=1", "https://storage.googleapis.com/bucket/v.mp4",
		"https://xn--fiqs8s.example.cn/v.mp4", "https://a_b.example.com/v.mp4", "http://[2606:4700:4700::1111]/v.mp4",
		"https://home.example.com/v.mp4", "https://corporate.com/v.mp4", "https://svc.example.com/v.mp4",
		"https://example.com?@10.0.0.1/", "https://example.com/视频.mp4",
	}
	internal := []string{
		// Addresses in every notation.
		"http://10.0.0.1/v", "http://10.0.0.1./v", "http://10.0.0.1../v", "http://172.16.0.1/v", "http://192.168.1.2/v", "http://127.0.0.1/v",
		"http://0/v", "http://127.1/v", "http://0x7f.1/v", "http://0177.0.0.1/v", "http://2130706433/v", "http://1.2.3.4.5/v",
		"http://169.254.169.254/v", "http://100.64.0.1/v", "http://100.100.100.200/v",
		"http://[::1]/v", "http://[::]/v", "http://[::ffff:10.0.0.1]/v", "http://[::ffff:a00:1]/v", "http://[::a00:1]/v", "http://[64:ff9b::a00:1]/v",
		"http://[64:ff9b:1::a00:1]/v", "http://[2002:a00:1::]/v", "http://[fd00::1]/v", "http://[fc00::1]/v", "http://[fe80::1]/v",
		"http://[fe80::1%25eth0]/v", "http://[fec0::1]/v", "http://[ff02::1]/v", "http://[2001:db8::1]/v",
		// Letters that a browser or a library turns into others.
		"http://１２７.0.0.1/v", "http://127。0。0。1/v", "http://localhoſt/v", "http://metadata.google.ⓘnternal/v", "http://%EF%BC%91%EF%BC%90.0.0.1/v",
		// Names of private networks.
		"http://localhost/v", "http://localhost../v", "http://a.localhost/v", "http://storage/v", "http://storage.internal/v", "http://storage.internal../v",
		"http://nas.local/v", "http://nas.localdomain/v", "http://nas.intranet/v", "http://nas.private/v", "http://nas.corp/v", "http://nas.home/v",
		"http://nas.lan/v", "http://nas.home.arpa/v", "http://minio.default.svc/v", "http://minio.default.svc./v", "http://minio.default.svc.cluster.local/v",
		"http://minio.kube-system/v", "http://minio.default/v", "http://MINIO.Default.SVC/v",
		// Names that hold an address.
		"http://10.0.0.1.nip.io/v", "http://10-0-0-1.sslip.io/v", "http://10.0.0.1.xip.io/v", "http://localtest.me/v", "http://a.localtest.me./v", "http://nip.io/v",
		// Other ways to say another host.
		"https://bob@example.com/v", "https://@10.0.0.1/v", "https://example.com\\@10.0.0.1/v", "https://10.0.0.1,.example.com/v", "https://a b.example.com/v",
		"https://a..example.com/v", "https://.example.com/v", "https:///v", "https://exam\tple.com/v", "ftp://example.com/v", "//example.com/v",
		// Files in the account of a supplier.
		"https://generativelanguage.googleapis.com/v1beta/files/1", "https://generativelanguage.googleapis.com../v1beta/files/1",
		"https://generativelanguage.mtls.googleapis.com/v1beta/files/1", "https://GenerativeLanguage.googleapis.com:443/v1beta/files/1",
		"https://www.generativelanguage.googleapis.com/v1beta/files/1",
		"https://content-generativelanguage.googleapis.com/v1beta/files/1",
	}
	for _, setting := range []struct{ ranges, loopback string }{{"", ""}, {"10.0.0.0/8,192.168.0.0/16,127.0.0.0/8,fc00::/7", "1"}} {
		t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", setting.ranges)
		t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", setting.loopback)
		for _, link := range public {
			if !isPublicLink(link) {
				t.Errorf("allowed ranges %q: %q is refused", setting.ranges, link)
			}
		}
		for _, link := range internal {
			if isPublicLink(link) {
				t.Errorf("allowed ranges %q: %q passes as public", setting.ranges, link)
			}
			for format, body := range linkedClips {
				if err := CheckBodyClips(withAddress(parseBody(t, body), link).(map[string]any), nil); !errors.Is(err, ErrIRVideoAddress) {
					t.Errorf("allowed ranges %q, %s, %q: %v", setting.ranges, format, link, err)
				}
			}
		}
	}
}

// A body is never changed, because it is sent as it was. The encoder of Messages
// builds typed lists.
func TestTakingLinksLeavesTheBodyAlone(t *testing.T) {
	const link = "https://example.com/v.mp4?X-Amz-Credential=1"
	typed := map[string]any{"messages": []map[string]any{{"role": "user", "content": []map[string]any{
		{"type": "video", "source": map[string]any{"type": "url", "url": link}},
	}}}}
	bodies := map[Protocol]map[string]any{"typed": typed}
	for format, body := range linkedClips {
		bodies[format] = withAddress(parseBody(t, body), link).(map[string]any)
	}
	for format, body := range bodies {
		before := string(must(json.Marshal(body)))
		rest, links := TakeClipLinks(body)
		if len(links) != 1 || strings.Contains(string(must(json.Marshal(rest))), "example.com") {
			t.Errorf("%s: %d links taken, left %v", format, len(links), rest)
		}
		if after := string(must(json.Marshal(body))); after != before {
			t.Errorf("%s: the body changed to %s", format, after)
		}
		if format == "typed" {
			continue // only read
		}
		if !links.PutBack(rest) || !reflect.DeepEqual(rest, body) {
			t.Errorf("%s: put back %v", format, rest)
		}
		if links.PutBack(map[string]any{}) {
			t.Errorf("%s: a lost link is not noticed", format)
		}
	}
	text := parseBody(t, chatWith(`{"type":"text","text":"`+link+`"}`))
	if rest, links := TakeClipLinks(text); len(links) != 0 || !reflect.DeepEqual(rest, text) || !links.PutBack(rest) {
		t.Errorf("a text is no link: %v", rest)
	}
}
