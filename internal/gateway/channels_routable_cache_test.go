package gateway

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/seal"
)

func resetSealedValidationCacheForTest() {
	channelSealedValidationCache.mu.Lock()
	clear(channelSealedValidationCache.entries)
	channelSealedValidationCache.mu.Unlock()
}

func newSealedTestChannel(t testing.TB, id, connID, baseURL, plaintext string) Channel {
	t.Helper()
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatalf("NewKeyringFromEnv: %v", err)
	}
	scopeID := id
	if connID != "" {
		scopeID = connID
	}
	cred, err := kr.SealOriginSecret(seal.KindChannel, scopeID, baseURL, []byte(plaintext))
	if err != nil {
		t.Fatalf("SealOriginSecret: %v", err)
	}
	return Channel{
		ID:               id,
		ConnectionID:     connID,
		Name:             "Channel " + id,
		Protocol:         "openai-chat",
		BaseURL:          baseURL,
		PublicModel:      "gpt-test",
		UpstreamModel:    "gpt-test",
		Proxy:            "direct",
		Enabled:          true,
		sealedSecret:     cred.Envelope,
		secretMaskedHint: cred.MaskedHint,
		secretKeyVersion: cred.KeyVersion,
	}
}

func uncachedSealedProblemForTest(c Channel) string {
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return "missing_seal_key"
	}
	plain, err := kr.OpenOriginSecret(seal.KindChannel, c.secretScopeID(), c.BaseURL, c.sealedSecret)
	if err != nil {
		return credentialProblemFromError(err)
	}
	empty := len(plain) == 0
	clear(plain)
	if empty {
		return "unopenable_credential"
	}
	return ""
}

func TestChannelRoutableSealedCacheMatchesUncached(t *testing.T) {
	resetSealedValidationCacheForTest()
	masterKey := testSealKey(61)
	t.Setenv(seal.EnvSealKeys, "k1:"+masterKey)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const secretMarker = "sk-marker-never-cached-in-routable-cache-987654"
	ch := newSealedTestChannel(t, "ch-valid", "conn-valid", "https://api.example.com/v1", secretMarker)
	emptyCh := newSealedTestChannel(t, "ch-empty", "conn-empty", "https://api.example.com/v1", "")
	brokenCh := ch
	brokenCh.ID = "ch-broken"
	brokenCh.sealedSecret = "v2:k1:not-valid-base64!!!"

	// 连续多次调用 routable/configurationProblem 必须与未缓存逻辑完全一致。
	for i := range 5 {
		if !ch.routable() || ch.configurationProblem() != uncachedSealedProblemForTest(ch) {
			t.Fatalf("iter %d: expected valid channel routable, got problem=%q", i, ch.configurationProblem())
		}
		if emptyCh.routable() || emptyCh.configurationProblem() != "unopenable_credential" {
			t.Fatalf("iter %d: expected empty secret unopenable_credential, got problem=%q", i, emptyCh.configurationProblem())
		}
		if brokenCh.routable() || brokenCh.configurationProblem() != "unopenable_credential" {
			t.Fatalf("iter %d: expected broken envelope unopenable_credential, got problem=%q", i, brokenCh.configurationProblem())
		}
	}

	// resolveSealedSecret 保持实时解封，不走校验缓存。
	gotSecret, err := ch.resolveSealedSecret()
	if err != nil || gotSecret != secretMarker {
		t.Fatalf("resolveSealedSecret() = (%q, %v), want (%q, nil)", gotSecret, err, secretMarker)
	}

	// 校验缓存中绝不包含明文密钥，也不包含原始主密钥。
	channelSealedValidationCache.mu.RLock()
	defer channelSealedValidationCache.mu.RUnlock()
	if len(channelSealedValidationCache.entries) < 3 {
		t.Fatalf("expected at least 3 cached validation entries, got %d", len(channelSealedValidationCache.entries))
	}
	for k, v := range channelSealedValidationCache.entries {
		if strings.Contains(v, secretMarker) || strings.Contains(v, masterKey) {
			t.Fatalf("cache value leaked secret material: %q", v)
		}
		if strings.Contains(k.scopeID, secretMarker) || strings.Contains(k.baseURL, secretMarker) || strings.Contains(k.sealedSecret, secretMarker) {
			t.Fatalf("cache key leaked plaintext secret: %+v", k)
		}
		if strings.Contains(k.scopeID, masterKey) || strings.Contains(k.baseURL, masterKey) || strings.Contains(k.sealedSecret, masterKey) {
			t.Fatalf("cache key leaked master key: %+v", k)
		}
	}
}

func TestChannelRoutableSealedCacheInvalidatesOnEnvChange(t *testing.T) {
	resetSealedValidationCacheForTest()
	k1 := testSealKey(62)
	k2 := testSealKey(63)
	kWrong := testSealKey(64)

	// 场景 1：TOLLARCH_CREDENTIAL_SEAL_KEYS 变更、清空与错误密钥切换。
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	ch := newSealedTestChannel(t, "ch-env", "conn-env", "https://api.example.com/v1", "sk-env-secret-123456")
	if !ch.routable() || ch.configurationProblem() != "" {
		t.Fatalf("expected routable with k1, got problem=%q", ch.configurationProblem())
	}

	t.Setenv(seal.EnvSealKeys, "")
	if ch.routable() || ch.configurationProblem() != "missing_seal_key" {
		t.Fatalf("clearing EnvSealKeys must fail closed with missing_seal_key, got problem=%q", ch.configurationProblem())
	}

	t.Setenv(seal.EnvSealKeys, "k1:"+kWrong)
	if ch.routable() || ch.configurationProblem() != "unopenable_credential" {
		t.Fatalf("wrong EnvSealKeys must fail closed with unopenable_credential, got problem=%q", ch.configurationProblem())
	}

	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	if !ch.routable() || ch.configurationProblem() != "" {
		t.Fatalf("restoring EnvSealKeys should recover routability, got problem=%q", ch.configurationProblem())
	}

	// 场景 2：EnvSealKeys 与 EnvSealKey 共存时清空 EnvSealKeys，立即回退到 EnvSealKey 并重新校验。
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, k2)
	t.Setenv(seal.EnvPreviousSealKey, "")
	if !ch.routable() || ch.configurationProblem() != "" {
		t.Fatalf("expected routable when EnvSealKeys takes precedence over EnvSealKey, got problem=%q", ch.configurationProblem())
	}
	t.Setenv(seal.EnvSealKeys, "")
	if ch.routable() || ch.configurationProblem() != "unopenable_credential" {
		t.Fatalf("falling back to unrelated EnvSealKey must fail closed with unopenable_credential, got problem=%q", ch.configurationProblem())
	}

	// 场景 3：TOLLARCH_CREDENTIAL_SEAL_KEY + TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY 轮转与撤销。
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv(seal.EnvSealKey, k1)
	t.Setenv(seal.EnvPreviousSealKey, "")

	legacyCh := newSealedTestChannel(t, "ch-single", "conn-single", "https://api.example.com/v1", "sk-single-secret-123456")
	if !legacyCh.routable() || legacyCh.configurationProblem() != "" {
		t.Fatalf("expected routable with EnvSealKey=k1, got problem=%q", legacyCh.configurationProblem())
	}

	// 轮转至 primary=k2, previous=k1 时仍应可路由。
	t.Setenv(seal.EnvSealKey, k2)
	t.Setenv(seal.EnvPreviousSealKey, k1)
	if !legacyCh.routable() || legacyCh.configurationProblem() != "" {
		t.Fatalf("expected routable with primary=k2 previous=k1, got problem=%q", legacyCh.configurationProblem())
	}

	// 清除 TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY 后必须立即失效并 fail-closed。
	t.Setenv(seal.EnvPreviousSealKey, "")
	if legacyCh.routable() || legacyCh.configurationProblem() != "unopenable_credential" {
		t.Fatalf("clearing EnvPreviousSealKey must fail closed with unopenable_credential, got problem=%q", legacyCh.configurationProblem())
	}

	// 清除 TOLLARCH_CREDENTIAL_SEAL_KEY 后必须立即返回 missing_seal_key。
	t.Setenv(seal.EnvSealKey, "")
	if legacyCh.routable() || legacyCh.configurationProblem() != "missing_seal_key" {
		t.Fatalf("clearing EnvSealKey must fail closed with missing_seal_key, got problem=%q", legacyCh.configurationProblem())
	}

	// 场景 4：超长密钥环（> 512 字节，覆盖堆回退哈希分支）等长替换与移除。
	var longParts []string
	for i := range 12 {
		longParts = append(longParts, fmt.Sprintf("k%d:%s", i+1, testSealKey(byte(80+i))))
	}
	longSpec := strings.Join(longParts, ",")
	t.Setenv(seal.EnvSealKeys, longSpec)
	longCh := newSealedTestChannel(t, "ch-long", "conn-long", "https://api.example.com/v1", "sk-long-secret-123456")
	if !longCh.routable() {
		t.Fatalf("expected routable with large keyring, got problem=%q", longCh.configurationProblem())
	}
	// 等长替换首位密钥内容（长度完全不变），必须立即失效并 fail-closed。
	equalLenParts := append([]string(nil), longParts...)
	equalLenParts[0] = fmt.Sprintf("k1:%s", testSealKey(199))
	equalLenSpec := strings.Join(equalLenParts, ",")
	if len(equalLenSpec) != len(longSpec) {
		t.Fatalf("expected equal-length large keyring spec: %d != %d", len(equalLenSpec), len(longSpec))
	}
	t.Setenv(seal.EnvSealKeys, equalLenSpec)
	if longCh.routable() || longCh.configurationProblem() != "unopenable_credential" {
		t.Fatalf("equal-length replacement in large keyring must fail closed, got problem=%q", longCh.configurationProblem())
	}
	// 恢复后重新可路由，再移除首位密钥（k1）后应立即失效。
	t.Setenv(seal.EnvSealKeys, longSpec)
	if !longCh.routable() {
		t.Fatalf("restoring large keyring should recover routability, got problem=%q", longCh.configurationProblem())
	}
	t.Setenv(seal.EnvSealKeys, strings.Join(longParts[1:], ","))
	if longCh.routable() || longCh.configurationProblem() != "unopenable_credential" {
		t.Fatalf("dropping primary key from large keyring must fail closed, got problem=%q", longCh.configurationProblem())
	}
}

func TestChannelRoutableSealedCacheInvalidatesOnKeyRotation(t *testing.T) {
	resetSealedValidationCacheForTest()
	k1 := testSealKey(65)
	k2 := testSealKey(66)

	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	ch := newSealedTestChannel(t, "ch-rot", "conn-rot", "https://api.example.com/v1", "sk-rotate-secret-123456")
	if !ch.routable() {
		t.Fatalf("expected routable under k1, got problem=%q", ch.configurationProblem())
	}

	// 双密钥共存期保持可路由。
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	if !ch.routable() {
		t.Fatalf("expected routable under k2,k1, got problem=%q", ch.configurationProblem())
	}

	// 退役旧密钥 k1 后，未重封的通道必须立即拒绝路由。
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	if ch.routable() || ch.configurationProblem() != "unopenable_credential" {
		t.Fatalf("dropping retired key k1 must fail closed with unopenable_credential, got problem=%q", ch.configurationProblem())
	}
}

func TestChannelRoutableSealedCacheInvalidatesOnChannelMetadataChange(t *testing.T) {
	resetSealedValidationCacheForTest()
	k1 := testSealKey(67)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	ch := newSealedTestChannel(t, "ch-meta", "conn-meta", "https://api.example.com/v1", "sk-meta-secret-123456")
	if !ch.routable() || ch.configurationProblem() != "" {
		t.Fatalf("expected initial channel routable, got problem=%q", ch.configurationProblem())
	}

	// 修改 BaseURL 到其他源后必须立即报 credential_origin_mismatch。
	changedOrigin := ch
	changedOrigin.BaseURL = "https://other.example.com/v1"
	if changedOrigin.routable() || changedOrigin.configurationProblem() != "credential_origin_mismatch" {
		t.Fatalf("changing BaseURL must fail closed with credential_origin_mismatch, got problem=%q", changedOrigin.configurationProblem())
	}

	// 修改 secretScopeID（ConnectionID）后必须立即报 credential_origin_mismatch。
	changedScope := ch
	changedScope.ConnectionID = "conn-other"
	if changedScope.routable() || changedScope.configurationProblem() != "credential_origin_mismatch" {
		t.Fatalf("changing secretScopeID must fail closed with credential_origin_mismatch, got problem=%q", changedScope.configurationProblem())
	}

	// 篡改 sealedSecret 后必须立即报 unopenable_credential。
	tampered := ch
	tampered.sealedSecret = ch.sealedSecret[:len(ch.sealedSecret)-4] + "AAAA"
	if tampered.routable() || tampered.configurationProblem() != "unopenable_credential" {
		t.Fatalf("tampering sealedSecret must fail closed with unopenable_credential, got problem=%q", tampered.configurationProblem())
	}

	// 代理状态检查必须保持实时，不因密封凭据命中缓存而跳过。
	missingProxy := ch
	missingProxy.Proxy = "managed-proxy-missing"
	if missingProxy.routable() || missingProxy.configurationProblem() != "missing_proxy" {
		t.Fatalf("missing proxy must remain live and return missing_proxy, got problem=%q", missingProxy.configurationProblem())
	}
}

func TestChannelRoutableSealedCacheBoundedSize(t *testing.T) {
	resetSealedValidationCacheForTest()
	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(68))
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const total = maxSealedValidationCacheEntries + 200
	for i := range total {
		ch := Channel{
			ID:           fmt.Sprintf("ch-%d", i),
			BaseURL:      "https://api.example.com/v1",
			Proxy:        "direct",
			Enabled:      true,
			sealedSecret: fmt.Sprintf("v2:k1:invalid-%d", i),
		}
		if prob := ch.configurationProblem(); prob != "unopenable_credential" {
			t.Fatalf("entry %d: got problem=%q, want unopenable_credential", i, prob)
		}
	}

	channelSealedValidationCache.mu.RLock()
	size := len(channelSealedValidationCache.entries)
	channelSealedValidationCache.mu.RUnlock()
	if size > maxSealedValidationCacheEntries {
		t.Fatalf("cache size %d exceeded bound %d", size, maxSealedValidationCacheEntries)
	}
}

func TestChannelRoutableSealedCacheConcurrent(t *testing.T) {
	resetSealedValidationCacheForTest()
	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(69))
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const numChannels = 10
	channels := make([]Channel, numChannels)
	for i := range numChannels {
		channels[i] = newSealedTestChannel(
			t,
			fmt.Sprintf("ch-conc-%d", i),
			fmt.Sprintf("conn-conc-%d", i),
			fmt.Sprintf("https://api-%d.example.com/v1", i),
			fmt.Sprintf("sk-conc-secret-%02d-abcdef", i),
		)
	}
	bad := channels[0]
	bad.BaseURL = "https://wrong-origin.example.com/v1"

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 200 {
				ch := channels[(worker+iter)%numChannels]
				if !ch.routable() {
					errCh <- fmt.Errorf("worker %d iter %d: expected %s routable", worker, iter, ch.ID)
					return
				}
				if bad.routable() || bad.configurationProblem() != "credential_origin_mismatch" {
					errCh <- fmt.Errorf("worker %d iter %d: expected bad channel origin mismatch", worker, iter)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// 环境在算出查询指纹之后、读取密钥环之前切换时，结果只能写入实际所用环境的指纹。
func TestChannelRoutableSealedCacheEnvSwitchDuringMissNoPoisoning(t *testing.T) {
	resetSealedValidationCacheForTest()
	k1 := "k1:" + testSealKey(72)
	k2 := "k2:" + testSealKey(73)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")
	t.Setenv(seal.EnvSealKeys, k2)
	ch := newSealedTestChannel(t, "ch-switch", "conn-switch", "https://switch.example.com/v1", "sk-switch-secret-value")
	t.Setenv(seal.EnvSealKeys, k1)

	// 持有写锁，让检查停在 lookup：此时它已按 k1 算出查询指纹。
	channelSealedValidationCache.mu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			channelSealedValidationCache.mu.Unlock()
		}
	}
	defer unlock()
	during := make(chan string, 1)
	go func() { during <- ch.configurationProblem() }()
	waitForSealedCacheLookup(t)
	t.Setenv(seal.EnvSealKeys, k2)
	unlock()
	if got := <-during; got != "" {
		t.Fatalf("check during the switch = %q, want routable with k2", got)
	}

	for _, spec := range []string{k1, k2, "", k1} {
		t.Setenv(seal.EnvSealKeys, spec)
		if got, want := ch.configurationProblem(), uncachedSealedProblemForTest(ch); got != want {
			t.Fatalf("poisoned cache for spec=%q: got %q, want %q", spec, got, want)
		}
	}
}

// waitForSealedCacheLookup 等到有 goroutine 阻塞在缓存 lookup 的读锁上。
func waitForSealedCacheLookup(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(stack, "(*sealedValidationCache).lookup") && strings.Contains(stack, "(*RWMutex).RLock") {
				return
			}
		}
	}
	t.Fatal("the check did not reach the cache lookup")
}

func BenchmarkChannelRoutable10Sealed(b *testing.B) {
	resetSealedValidationCacheForTest()
	b.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(71))
	b.Setenv(seal.EnvSealKey, "")
	b.Setenv(seal.EnvPreviousSealKey, "")

	channels := make([]Channel, 10)
	for i := range channels {
		channels[i] = newSealedTestChannel(
			b,
			fmt.Sprintf("ch-bench-sealed-%d", i),
			fmt.Sprintf("conn-bench-sealed-%d", i),
			"https://api.example.com/v1",
			fmt.Sprintf("sk-bench-secret-%02d-1234567890", i),
		)
		// 预热缓存，衡量热路径重复 routable() 开销。
		if !channels[i].routable() {
			b.Fatalf("channel %d not routable", i)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for i := range channels {
			if !channels[i].routable() {
				b.Fatalf("channel %d not routable", i)
			}
		}
	}
}

func BenchmarkChannelRoutable10PlainEnv(b *testing.B) {
	channels := make([]Channel, 10)
	for i := range channels {
		envName := fmt.Sprintf("TOLLARCH_CHANNEL_KEY_BENCH_%d", i)
		b.Setenv(envName, fmt.Sprintf("sk-plain-bench-%02d-1234567890", i))
		channels[i] = Channel{
			ID:            fmt.Sprintf("ch-bench-plain-%d", i),
			Name:          fmt.Sprintf("Plain %d", i),
			Protocol:      "openai-chat",
			BaseURL:       "https://api.example.com/v1",
			CredentialEnv: envName,
			PublicModel:   "gpt-test",
			UpstreamModel: "gpt-test",
			Proxy:         "direct",
			Enabled:       true,
		}
		if !channels[i].routable() {
			b.Fatalf("channel %d not routable", i)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for i := range channels {
			if !channels[i].routable() {
				b.Fatalf("channel %d not routable", i)
			}
		}
	}
}
