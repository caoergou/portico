package provider

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// verifyTestSigV4 independently recomputes AWS4-HMAC-SHA256 on the received
// request using the signed headers listed in Authorization, failing if any
// signed header, host, query parameter, path, or body byte drifted after signing.
func verifyTestSigV4(t *testing.T, r *http.Request, creds AWSIAMCredentials, wantRegion, wantService string) {
	t.Helper()
	auth := r.Header.Get("Authorization")
	const prefix = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(auth, prefix) {
		t.Fatalf("Authorization missing AWS4-HMAC-SHA256 prefix: %q", auth)
	}
	fields := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(auth, prefix), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			t.Fatalf("malformed Authorization part %q", part)
		}
		fields[k] = v
	}
	wantScope := r.Header.Get("X-Amz-Date")
	if len(wantScope) < 8 {
		t.Fatalf("missing X-Amz-Date: %q", wantScope)
	}
	dateStamp := wantScope[:8]
	scope := dateStamp + "/" + wantRegion + "/" + wantService + "/aws4_request"
	if got, want := fields["Credential"], creds.AccessKeyID+"/"+scope; got != want {
		t.Fatalf("Credential = %q; want %q", got, want)
	}
	signedList := strings.Split(fields["SignedHeaders"], ";")
	if len(signedList) == 0 {
		t.Fatal("empty SignedHeaders")
	}

	var bodyBytes []byte
	if r.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
	}
	sum := sha256.Sum256(bodyBytes)
	wantBodyHash := hex.EncodeToString(sum[:])
	if got := r.Header.Get("X-Amz-Content-Sha256"); got != wantBodyHash {
		t.Fatalf("X-Amz-Content-Sha256 = %q; want %q", got, wantBodyHash)
	}
	if creds.SessionToken != "" && r.Header.Get("X-Amz-Security-Token") != creds.SessionToken {
		t.Fatalf("X-Amz-Security-Token = %q; want session token", r.Header.Get("X-Amz-Security-Token"))
	}

	var canonHeaders strings.Builder
	for _, name := range signedList {
		var vals []string
		if name == "host" {
			host := r.Host
			if host == "" && r.URL != nil {
				host = r.URL.Host
			}
			vals = []string{strings.TrimSuffix(strings.ToLower(host), ":443")}
		} else {
			vals = r.Header.Values(name)
		}
		if len(vals) == 0 {
			t.Fatalf("signed header %q missing on request", name)
		}
		cleaned := make([]string, 0, len(vals))
		for _, v := range vals {
			cleaned = append(cleaned, collapseHeaderSpaces(v))
		}
		canonHeaders.WriteString(name)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.Join(cleaned, ","))
		canonHeaders.WriteByte('\n')
	}

	canonReq := strings.Join([]string{
		r.Method,
		sigv4CanonicalURI(r.URL),
		sigv4CanonicalQuery(r.URL.RawQuery),
		canonHeaders.String(),
		fields["SignedHeaders"],
		wantBodyHash,
	}, "\n")
	reqHash := sha256.Sum256([]byte(canonReq))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		wantScope,
		scope,
		hex.EncodeToString(reqHash[:]),
	}, "\n")

	mac := func(key []byte, data string) []byte {
		h := hmac.New(sha256.New, key)
		_, _ = h.Write([]byte(data))
		return h.Sum(nil)
	}
	kDate := mac([]byte("AWS4"+creds.SecretAccessKey), dateStamp)
	kRegion := mac(kDate, wantRegion)
	kService := mac(kRegion, wantService)
	kSigning := mac(kService, "aws4_request")
	wantSig := hex.EncodeToString(mac(kSigning, stringToSign))
	if got := fields["Signature"]; got != wantSig {
		t.Fatalf("Signature mismatch:\n got: %s\nwant: %s\ncanonical request:\n%s", got, wantSig, canonReq)
	}
}

func TestSigV4OfficialIAMVector(t *testing.T) {
	// Official AWS SigV4 documentation test vector:
	// GET https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08
	creds := AWSIAMCredentials{
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}
	ts := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)

	kSigning := sigv4SigningKey(creds.SecretAccessKey, "20150830", "us-east-1", "iam")
	if got, want := hex.EncodeToString(kSigning), "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9"; got != want {
		t.Fatalf("signing key = %s; want %s", got, want)
	}

	req, err := http.NewRequest(http.MethodGet, "https://iam.amazonaws.com/?Version=2010-05-08&Action=ListUsers", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")

	if err := signSigV4Request(req, creds, "us-east-1", "iam", ts); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("X-Amz-Date"); got != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date = %q", got)
	}
	if got := req.Header.Get("X-Amz-Content-Sha256"); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("X-Amz-Content-Sha256 = %q", got)
	}
	verifyTestSigV4(t, req, creds, "us-east-1", "iam")
}

func TestSigV4QuerySortingAndRFC3986Encoding(t *testing.T) {
	rawQuery := "Param2=value2&Param1=value2&Param1=value1&space=a+b%2Bc&tilde=~&star=*&bare"
	got := sigv4CanonicalQuery(rawQuery)
	want := "Param1=value1&Param1=value2&Param2=value2&bare=&space=a%20b%2Bc&star=%2A&tilde=~"
	if got != want {
		t.Fatalf("sigv4CanonicalQuery(%q) =\n %q\nwant:\n %q", rawQuery, got, want)
	}
}

func TestSigV4PathNormalizationAndSpecialChars(t *testing.T) {
	for _, tc := range []struct {
		rawURL string
		want   string
	}{
		{"https://bedrock.us-east-1.amazonaws.com", "/"},
		{"https://bedrock.us-east-1.amazonaws.com/foundation-models", "/foundation-models"},
		{"https://bedrock.us-east-1.amazonaws.com/a//b/./c/../d/", "/a/b/d/"},
		{"https://bedrock-runtime.us-east-1.amazonaws.com/model/openai.gpt-oss-120b-1:0/invoke", "/model/openai.gpt-oss-120b-1%3A0/invoke"},
		{"https://bedrock.us-east-1.amazonaws.com/documents%20and%20settings/", "/documents%2520and%2520settings/"},
	} {
		req, err := http.NewRequest(http.MethodGet, tc.rawURL, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.rawURL, err)
		}
		if got := sigv4CanonicalURI(req.URL); got != tc.want {
			t.Errorf("sigv4CanonicalURI(%q) = %q; want %q", tc.rawURL, got, tc.want)
		}
	}
}

func TestSigV4HeaderCanonicalizationSessionTokenAndStaleHeaderPurge(t *testing.T) {
	creds := AWSIAMCredentials{
		AccessKeyID:     "ASIA" + strings.Repeat("B", 16),
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		SessionToken:    "AQoDYXdzEJr//test-session-token==",
	}
	ts := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	req, err := http.NewRequest(http.MethodGet, "https://BEDROCK.US-WEST-2.AMAZONAWS.COM:443/inference-profiles?maxResults=100", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Add("X-Custom-Multi", "  first   value  ")
	req.Header.Add("X-Custom-Multi", "\tsecond\t\tvalue ")
	// Caller-supplied spoofing headers must be replaced cleanly.
	req.Header["x-amz-security-token"] = []string{"spoofed-lowercase-token"}
	req.Header["x-amz-date"] = []string{"19990101T000000Z"}
	req.Header.Set("Authorization", "Bearer spoofed")

	if err := SignBedrockRequest(req, creds, ts); err != nil {
		t.Fatal(err)
	}
	if req.Host != "bedrock.us-west-2.amazonaws.com" {
		t.Fatalf("req.Host = %q; want canonical host without :443", req.Host)
	}
	if vals := req.Header.Values("X-Amz-Security-Token"); len(vals) != 1 || vals[0] != creds.SessionToken {
		t.Fatalf("X-Amz-Security-Token values = %v", vals)
	}
	if _, spoofSurvived := req.Header["x-amz-security-token"]; spoofSurvived {
		t.Fatal("non-canonical x-amz-security-token survived signing")
	}
	if !strings.Contains(req.Header.Get("Authorization"), "x-amz-security-token") {
		t.Fatalf("Authorization missing x-amz-security-token in SignedHeaders: %s", req.Header.Get("Authorization"))
	}
	verifyTestSigV4(t, req, creds, "us-west-2", "bedrock")
}

func TestSigV4PayloadSHA256BodyReReadabilityAndTamperDetection(t *testing.T) {
	creds := AWSIAMCredentials{
		AccessKeyID:     "AKIA" + strings.Repeat("C", 16),
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}
	payload := `{"model":"anthropic.claude-sonnet-4-6","messages":[{"role":"user","content":"ping"}]}`
	req, err := http.NewRequest(http.MethodPost, "https://bedrock-runtime.eu-central-1.amazonaws.com/openai/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	ts := time.Date(2026, 12, 18, 13, 45, 0, 0, time.UTC)

	if err := SignBedrockRequest(req, creds, ts); err != nil {
		t.Fatal(err)
	}

	// Body and GetBody must remain readable from byte 0 after signing.
	gotBody, err := io.ReadAll(req.Body)
	if err != nil || string(gotBody) != payload {
		t.Fatalf("body after signing = %q, err=%v; want %q", gotBody, err, payload)
	}
	rc, err := req.GetBody()
	if err != nil {
		t.Fatalf("GetBody: %v", err)
	}
	req.Body = rc
	verifyTestSigV4(t, req, creds, "eu-central-1", "bedrock")

	// Reset body via GetBody and verify that mutating any signed header or host invalidates the signature.
	rc2, _ := req.GetBody()
	tampered := req.Clone(req.Context())
	tampered.Body = rc2
	tampered.Header.Set("Content-Type", "text/plain")
	if sigv4MatchesForTest(tampered, creds, "eu-central-1", "bedrock") {
		t.Fatal("mutating a signed Content-Type header did not invalidate SigV4 signature")
	}

	rc3, _ := req.GetBody()
	tamperedHost := req.Clone(req.Context())
	tamperedHost.Body = rc3
	tamperedHost.Host = "bedrock-runtime.us-east-1.amazonaws.com"
	if sigv4MatchesForTest(tamperedHost, creds, "eu-central-1", "bedrock") {
		t.Fatal("mutating Host after signing did not invalidate SigV4 signature")
	}
}

func sigv4MatchesForTest(r *http.Request, creds AWSIAMCredentials, region, service string) bool {
	origAuth := r.Header.Get("Authorization")
	ts, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		return false
	}
	clone := r.Clone(r.Context())
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		clone.Body = io.NopCloser(strings.NewReader(string(raw)))
	}
	// Re-sign keeping the mutated headers/host and compare the resulting Authorization header.
	if err := signSigV4Request(clone, creds, region, service, ts); err != nil {
		return false
	}
	return clone.Header.Get("Authorization") == origAuth
}

func TestSigV4BedrockOriginBindingRefusesUntrustedHosts(t *testing.T) {
	creds := AWSIAMCredentials{
		AccessKeyID:     "AKIA" + strings.Repeat("D", 16),
		SecretAccessKey: "secret-marker-never-leak",
	}
	ts := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if _, _, _, err := bedrockSigV4Target("https://bedrock-runtime.{region}.amazonaws.com/openai/v1"); !errors.Is(err, ErrSigV4Origin) {
		t.Fatalf("unsubstituted template accepted: %v", err)
	}
	for _, badURL := range []string{
		"http://bedrock-runtime.us-east-1.amazonaws.com/openai/v1/chat/completions",
		"https://bedrock-runtime.us-east-1.amazonaws.com:8443/openai/v1/chat/completions",
		"https://user@bedrock-runtime.us-east-1.amazonaws.com/openai/v1/chat/completions",
		"https://bedrock-runtime.us-east-1.amazonaws.com.evil.example/openai/v1/chat/completions",
		"https://s3.us-east-1.amazonaws.com/bucket/key",
		"https://sts.us-east-1.amazonaws.com/",
		"https://relay.example.com/openai/v1/chat/completions",
		"https://bedrock-runtime.invalid-region.amazonaws.com/openai/v1/chat/completions",
	} {
		req, err := http.NewRequest(http.MethodPost, badURL, nil)
		if err != nil {
			t.Fatalf("%s: %v", badURL, err)
		}
		err = SignBedrockRequest(req, creds, ts)
		if !errors.Is(err, ErrSigV4Origin) {
			t.Errorf("SignBedrockRequest(%q) = %v; want ErrSigV4Origin", badURL, err)
		}
		if req.Header.Get("Authorization") != "" || req.Header.Get("X-Amz-Security-Token") != "" {
			t.Errorf("untrusted origin %q received AWS headers: %v", badURL, req.Header)
		}
		if err != nil && (strings.Contains(err.Error(), creds.AccessKeyID) || strings.Contains(err.Error(), creds.SecretAccessKey)) {
			t.Fatalf("error leaked credential material: %v", err)
		}
	}
}

func TestParseAWSIAMCredentialFormatsAndRedaction(t *testing.T) {
	akid := "AKIA" + strings.Repeat("E", 16)
	asia := "ASIA" + strings.Repeat("F", 16)
	const secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	const token = "AQoDYXdzEJr//session=="

	valid := []struct {
		name      string
		raw       string
		wantID    string
		wantToken string
	}{
		{
			name:   "snake_case json",
			raw:    `{"access_key_id":"` + akid + `","secret_access_key":"` + secret + `"}`,
			wantID: akid,
		},
		{
			name:      "snake_case json with session_token",
			raw:       `{"access_key_id":"` + asia + `","secret_access_key":"` + secret + `","session_token":"` + token + `"}`,
			wantID:    asia,
			wantToken: token,
		},
		{
			name:      "aws cli PascalCase json",
			raw:       `{"AccessKeyId":"` + asia + `","SecretAccessKey":"` + secret + `","SessionToken":"` + token + `"}`,
			wantID:    asia,
			wantToken: token,
		},
		{
			name:      "sts Credentials envelope",
			raw:       `{"Credentials":{"AccessKeyId":"` + asia + `","SecretAccessKey":"` + secret + `","Token":"` + token + `"}}`,
			wantID:    asia,
			wantToken: token,
		},
		{
			name:   "compact colon AKIA",
			raw:    akid + ":" + secret,
			wantID: akid,
		},
		{
			name:      "compact colon ASIA with token",
			raw:       asia + ":" + secret + ":" + token,
			wantID:    asia,
			wantToken: token,
		},
		{
			name:      "ini block",
			raw:       "[default]\naws_access_key_id = " + asia + "\naws_secret_access_key = " + secret + "\naws_session_token = " + token,
			wantID:    asia,
			wantToken: token,
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			if !IsAWSIAMCredential(tc.raw) {
				t.Fatalf("IsAWSIAMCredential(%s) = false; want true", tc.name)
			}
			got, err := ParseAWSIAMCredential(tc.raw)
			if err != nil {
				t.Fatalf("ParseAWSIAMCredential(%s): %v", tc.name, err)
			}
			if got.AccessKeyID != tc.wantID || got.SecretAccessKey != secret || got.SessionToken != tc.wantToken {
				t.Fatalf("got %+v", got)
			}
		})
	}

	for _, plain := range []string{"ABSKQmVkcm9ja0FQSUtleQ==", "bedrock-api-key-test", "plain-bearer-token"} {
		if IsAWSIAMCredential(plain) {
			t.Errorf("plain bearer key %q misclassified as AWS IAM credential", plain)
		}
	}

	for _, invalid := range []string{
		"{",
		`{"type":"service_account","client_email":"a@b.iam.gserviceaccount.com","private_key":"pem"}`,
		`{"access_key_id":"` + akid + `"}`,
		`{"access_key_id":"","secret_access_key":"` + secret + `"}`,
		asia + ":" + secret, // STS ASIA key without session token must fail closed
		akid + ":",
		akid,
		akid + ":" + secret + ":tok:extra",
	} {
		_, err := ParseAWSIAMCredential(invalid)
		if !errors.Is(err, ErrAWSIAMCredential) {
			t.Errorf("ParseAWSIAMCredential(%.30q) = %v; want ErrAWSIAMCredential", invalid, err)
		}
		if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), akid) || strings.Contains(err.Error(), asia)) {
			t.Fatalf("error leaked secret material: %v", err)
		}
	}
}
