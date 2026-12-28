package provider

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	sigv4Algorithm       = "AWS4-HMAC-SHA256"
	sigv4Terminator      = "aws4_request"
	emptySHA256Hex       = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxSigV4PayloadBytes = 64 << 20
)

var (
	ErrAWSIAMCredential = errors.New("the stored AWS IAM credential is invalid")
	ErrSigV4Origin      = errors.New("AWS SigV4 signing is restricted to official AWS Bedrock HTTPS origins")

	awsCompactPrefixRe = regexp.MustCompile(`^(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{12,124}(?::.*)?$`)
	awsRegionHostRe    = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]{1,16}){1,3}-[0-9]{1,2}$`)
)

// AWSIAMCredentials holds an AWS access key pair and optional STS session token.
// Secret fields must never be written to logs, errors, or admin responses (INV-01 / INV-07).
type AWSIAMCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

type awsJSONFields struct {
	AccessKeyID     string `json:"access_key_id"`
	AccessKeyIDCLI  string `json:"AccessKeyId"`
	SecretAccessKey string `json:"secret_access_key"`
	SecretKeyCLI    string `json:"SecretAccessKey"`
	SessionToken    string `json:"session_token"`
	SessionTokenCLI string `json:"SessionToken"`
	TokenCLI        string `json:"Token"`
}

func (f awsJSONFields) resolve() (AWSIAMCredentials, bool) {
	akid := firstNonEmpty(f.AccessKeyID, f.AccessKeyIDCLI)
	secret := firstNonEmpty(f.SecretAccessKey, f.SecretKeyCLI)
	token := firstNonEmpty(f.SessionToken, f.SessionTokenCLI, f.TokenCLI)
	if akid == "" && secret == "" && token == "" {
		return AWSIAMCredentials{}, false
	}
	return AWSIAMCredentials{
		AccessKeyID:     strings.TrimSpace(akid),
		SecretAccessKey: strings.TrimSpace(secret),
		SessionToken:    strings.TrimSpace(token),
	}, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// IsAWSIAMCredential reports whether raw represents an AWS IAM credential
// (JSON object, compact AKIA/ASIA colon form, or AWS INI/env key-value block)
// rather than a plain bearer token or Google service account JSON.
func IsAWSIAMCredential(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || IsServiceAccountJSON(trimmed) {
		return false
	}
	if strings.HasPrefix(trimmed, "{") {
		if _, err := ParseAWSIAMCredential(trimmed); err == nil {
			return true
		}
		var probe map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &probe) != nil {
			return false
		}
		for _, k := range []string{"access_key_id", "AccessKeyId", "secret_access_key", "SecretAccessKey", "Credentials", "credentials"} {
			if _, ok := probe[k]; ok {
				return true
			}
		}
		return false
	}
	if awsCompactPrefixRe.MatchString(trimmed) {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, "aws_access_key_id") || strings.Contains(lower, "aws_secret_access_key")
}

// ParseAWSIAMCredential parses and validates an AWS IAM credential from JSON,
// compact "AKIA...:secret[:session_token]", or AWS INI/env lines.
// Any validation failure returns ErrAWSIAMCredential without echoing input.
func ParseAWSIAMCredential(raw string) (AWSIAMCredentials, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || IsServiceAccountJSON(trimmed) {
		return AWSIAMCredentials{}, ErrAWSIAMCredential
	}
	if strings.HasPrefix(trimmed, "{") {
		var envelope struct {
			awsJSONFields
			CredentialsUpper *awsJSONFields `json:"Credentials"`
			CredentialsLower *awsJSONFields `json:"credentials"`
		}
		if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
			return AWSIAMCredentials{}, ErrAWSIAMCredential
		}
		var creds AWSIAMCredentials
		var ok bool
		switch {
		case envelope.CredentialsUpper != nil:
			creds, ok = envelope.CredentialsUpper.resolve()
		case envelope.CredentialsLower != nil:
			creds, ok = envelope.CredentialsLower.resolve()
		default:
			creds, ok = envelope.awsJSONFields.resolve()
		}
		if !ok {
			return AWSIAMCredentials{}, ErrAWSIAMCredential
		}
		return validateAWSIAMCredentials(creds)
	}

	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "aws_access_key_id") || strings.Contains(lower, "aws_secret_access_key") {
		creds, err := parseAWSINICredential(trimmed)
		if err != nil {
			return AWSIAMCredentials{}, ErrAWSIAMCredential
		}
		return validateAWSIAMCredentials(creds)
	}

	parts := strings.Split(trimmed, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return AWSIAMCredentials{}, ErrAWSIAMCredential
	}
	creds := AWSIAMCredentials{
		AccessKeyID:     parts[0],
		SecretAccessKey: parts[1],
	}
	if len(parts) == 3 {
		if parts[2] == "" {
			return AWSIAMCredentials{}, ErrAWSIAMCredential
		}
		creds.SessionToken = parts[2]
	}
	return validateAWSIAMCredentials(creds)
}

func parseAWSINICredential(raw string) (AWSIAMCredentials, error) {
	var creds AWSIAMCredentials
	for _, segment := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' || r == ';' }) {
		line := strings.TrimSpace(segment)
		if line == "" || strings.HasPrefix(line, "#") || (strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]")) {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "aws_access_key_id":
			creds.AccessKeyID = v
		case "aws_secret_access_key":
			creds.SecretAccessKey = v
		case "aws_session_token", "aws_security_token":
			creds.SessionToken = v
		}
	}
	return creds, nil
}

func validateAWSIAMCredentials(creds AWSIAMCredentials) (AWSIAMCredentials, error) {
	if len(creds.AccessKeyID) < 8 || len(creds.AccessKeyID) > 128 || creds.SecretAccessKey == "" {
		return AWSIAMCredentials{}, ErrAWSIAMCredential
	}
	for _, r := range creds.AccessKeyID {
		if r > 127 || unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune(`/,=;"'`, r) {
			return AWSIAMCredentials{}, ErrAWSIAMCredential
		}
	}
	if hasDisallowedSecretRune(creds.SecretAccessKey) || (creds.SessionToken != "" && hasDisallowedSecretRune(creds.SessionToken)) {
		return AWSIAMCredentials{}, ErrAWSIAMCredential
	}
	if strings.HasPrefix(creds.AccessKeyID, "ASIA") && creds.SessionToken == "" {
		return AWSIAMCredentials{}, ErrAWSIAMCredential
	}
	return creds, nil
}

func hasDisallowedSecretRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

// bedrockSigV4Target restricts AWS SigV4 signing strictly to official Bedrock
// runtime and control-plane HTTPS hosts on default port 443 (INV-12 / INV-17).
func bedrockSigV4Target(rawURL string) (host, region, service string, err error) {
	host, ok := parseHTTPSOriginHost(rawURL)
	if !ok {
		return "", "", "", ErrSigV4Origin
	}
	for _, prefix := range []string{"bedrock-runtime.", "bedrock."} {
		if rest, matched := strings.CutPrefix(host, prefix); matched {
			if reg, matchedSuffix := strings.CutSuffix(rest, ".amazonaws.com"); matchedSuffix && awsRegionHostRe.MatchString(reg) {
				return host, reg, "bedrock", nil
			}
		}
	}
	return "", "", "", ErrSigV4Origin
}

// SignBedrockRequest signs req with AWS SigV4 for the bound official AWS Bedrock
// HTTPS endpoint, failing closed with ErrSigV4Origin on any other host.
func SignBedrockRequest(req *http.Request, creds AWSIAMCredentials, now time.Time) error {
	if req == nil || req.URL == nil {
		return ErrSigV4Origin
	}
	host, region, service, err := bedrockSigV4Target(req.URL.String())
	if err != nil {
		return err
	}
	if _, err := validateAWSIAMCredentials(creds); err != nil {
		return err
	}
	req.Host = host
	return signSigV4Request(req, creds, region, service, now)
}

func signSigV4Request(req *http.Request, creds AWSIAMCredentials, region, service string, now time.Time) error {
	if req == nil || req.URL == nil || creds.AccessKeyID == "" || creds.SecretAccessKey == "" || region == "" || service == "" {
		return ErrAWSIAMCredential
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	host = canonicalSigV4Host(req.URL.Scheme, host)
	if host == "" {
		return ErrSigV4Origin
	}
	req.Host = host

	payloadHash, err := hashAndRestoreRequestBody(req)
	if err != nil {
		return err
	}

	// Purge any pre-existing AWS authentication headers case-insensitively so
	// caller-supplied headers cannot spoof or duplicate signed values.
	for k := range req.Header {
		switch strings.ToLower(k) {
		case "authorization", "x-amz-date", "x-amz-content-sha256", "x-amz-security-token":
			delete(req.Header, k)
		}
	}

	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}

	canonicalHeaders, signedHeaders := sigv4CanonicalHeaders(req.Header, host)
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	canonicalRequest := strings.Join([]string{
		method,
		sigv4CanonicalURI(req.URL),
		sigv4CanonicalQuery(req.URL.RawQuery),
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	canonSum := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + region + "/" + service + "/" + sigv4Terminator
	stringToSign := strings.Join([]string{
		sigv4Algorithm,
		amzDate,
		scope,
		hex.EncodeToString(canonSum[:]),
	}, "\n")

	signingKey := sigv4SigningKey(creds.SecretAccessKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	req.Header.Set("Authorization",
		sigv4Algorithm+" Credential="+creds.AccessKeyID+"/"+scope+
			", SignedHeaders="+signedHeaders+
			", Signature="+signature)
	return nil
}

func canonicalSigV4Host(scheme, rawHost string) string {
	host := strings.ToLower(strings.TrimSpace(rawHost))
	switch strings.ToLower(scheme) {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}
	if host == "" || strings.ContainsFunc(host, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return ""
	}
	return host
}

func hashAndRestoreRequestBody(req *http.Request) (string, error) {
	if req.Body == nil || req.Body == http.NoBody {
		req.ContentLength = 0
		return emptySHA256Hex, nil
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxSigV4PayloadBytes+1))
	_ = req.Body.Close()
	if err != nil {
		return "", err
	}
	if len(raw) > maxSigV4PayloadBytes {
		return "", errors.New("outbound SigV4 request payload exceeds maximum size")
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	req.ContentLength = int64(len(raw))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func sigv4CanonicalURI(u *url.URL) string {
	if u == nil {
		return "/"
	}
	escaped := u.EscapedPath()
	if escaped == "" {
		return "/"
	}
	normalized := normalizeSigV4Path(escaped)
	parts := strings.Split(normalized, "/")
	for i, part := range parts {
		parts[i] = rfc3986Escape(part)
	}
	return strings.Join(parts, "/")
}

func normalizeSigV4Path(rawPath string) string {
	if rawPath == "" {
		return "/"
	}
	trailingSlash := len(rawPath) > 1 && strings.HasSuffix(rawPath, "/")
	var stack []string
	for _, seg := range strings.Split(rawPath, "/") {
		switch seg {
		case "", ".":
			if seg == "." && len(rawPath) > 1 {
				// handled by segment skipping; trailing "/." preserves directory intent
			}
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			stack = append(stack, seg)
		}
	}
	if strings.HasSuffix(rawPath, "/.") || strings.HasSuffix(rawPath, "/..") {
		trailingSlash = true
	}
	if len(stack) == 0 {
		return "/"
	}
	clean := "/" + strings.Join(stack, "/")
	if trailingSlash {
		clean += "/"
	}
	return clean
}

func sigv4CanonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type pair struct{ k, v string }
	parts := strings.Split(rawQuery, "&")
	pairs := make([]pair, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		rawK, rawV, _ := strings.Cut(part, "=")
		k, err := url.QueryUnescape(rawK)
		if err != nil {
			k = rawK
		}
		v, err := url.QueryUnescape(rawV)
		if err != nil {
			v = rawV
		}
		pairs = append(pairs, pair{k: rfc3986Escape(k), v: rfc3986Escape(v)})
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if c := strings.Compare(a.k, b.k); c != 0 {
			return c
		}
		return strings.Compare(a.v, b.v)
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

// sigv4SkippedHeaders excludes hop-by-hop and net/http transport-managed headers
// so wire transmission never alters any signed header after signing.
func isSkippedSigV4Header(lowerName string) bool {
	switch lowerName {
	case "", "authorization", "connection", "expect", "transfer-encoding",
		"user-agent", "accept-encoding", "content-length", "x-amzn-trace-id":
		return true
	}
	return false
}

func sigv4CanonicalHeaders(h http.Header, host string) (canonical, signed string) {
	byName := map[string][]string{
		"host": {collapseHeaderSpaces(host)},
	}
	for k, vals := range h {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "host" || isSkippedSigV4Header(lower) || len(vals) == 0 {
			continue
		}
		cleaned := byName[lower]
		for _, v := range vals {
			cleaned = append(cleaned, collapseHeaderSpaces(v))
		}
		byName[lower] = cleaned
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)

	var canon strings.Builder
	for _, name := range names {
		canon.WriteString(name)
		canon.WriteByte(':')
		canon.WriteString(strings.Join(byName[name], ","))
		canon.WriteByte('\n')
	}
	return canon.String(), strings.Join(names, ";")
}

func collapseHeaderSpaces(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	inSpace := false
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteByte(c)
	}
	return b.String()
}

func rfc3986Escape(s string) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0F])
		}
	}
	return b.String()
}

func sigv4SigningKey(secretAccessKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, sigv4Terminator)
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}
