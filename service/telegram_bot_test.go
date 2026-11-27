package service

import (
	"strings"
	"testing"
)

func TestTelegramDedupRing(t *testing.T) {
	// Clear ring state
	tgDedupMu.Lock()
	tgDedupRing = tgDedupRing[:0]
	tgDedupMu.Unlock()

	if !DeduplicateTelegramUpdate(1001) {
		t.Fatalf("first update must be accepted")
	}
	if DeduplicateTelegramUpdate(1001) {
		t.Fatalf("duplicate update must be dropped")
	}
	for i := int64(2000); i < 2600; i++ {
		DeduplicateTelegramUpdate(i)
	}
	// After 600 inserts (>512 ring), 1001 is evicted so re-seen returns true again.
	if !DeduplicateTelegramUpdate(1001) {
		t.Fatalf("evicted update id should not remain in 512 ring")
	}
}

func TestStripBotMentionUTF16WithEmoji(t *testing.T) {
	// Emoji "🏁" is 2 UTF-16 code units!
	text := "🏁 @paddock_helper_bot 查询用户名"
	ents := []TGMessageEntity{
		{Type: "mention", Offset: 3, Length: len("@paddock_helper_bot")},
	}
	cleaned := StripBotMentionUTF16(text, ents, "paddock_helper_bot")
	if cleaned != "🏁  查询用户名" && cleaned != "🏁 查询用户名" {
		if !strings.Contains(cleaned, "查询用户名") || strings.Contains(cleaned, "@paddock_helper_bot") {
			t.Fatalf("expected @mention stripped cleanly keeping emoji/cmd, got %q", cleaned)
		}
	}
}

func TestRenderTelegramChunkedUTF16Entities(t *testing.T) {
	un := "takotsubo"
	ev := RecordBroadcastEvent{
		EventKind:        "record_alltime",
		TrackName:        "🇲🇨 摩纳哥赛道",
		LapDisplay:       "1:00.629",
		Username:         "Takotsubo",
		RegSeq:           1,
		TelegramUsername: &un,
	}
	resp := RenderBroadcastForPlatform("# 纪录快讯\n{{at_me}}\n***{{paddock_name}}***", PlatformTelegram, ev)
	chunks := RenderTelegramChunked(resp)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d", len(chunks))
	}
	c := chunks[0]
	if !strings.Contains(c.Text, "@takotsubo") {
		t.Fatalf("expected @takotsubo mention in text: %q", c.Text)
	}
	foundBold := 0
	foundMention := 0
	for _, e := range c.Entities {
		switch e.Type {
		case "bold":
			foundBold++
		case "mention":
			foundMention++
		}
	}
	if foundBold != 2 || foundMention != 1 {
		t.Fatalf("expected 2 bold + 1 mention entities, got bold=%d mention=%d (%+v)", foundBold, foundMention, c.Entities)
	}
}

func TestAtMeEmptiesWhenIdentityMissing(t *testing.T) {
	ev := RecordBroadcastEvent{
		EventKind:  "record_alltime",
		TrackName:  "🇲🇨 摩纳哥赛道",
		LapDisplay: "1:00.629",
		Username:   "DriverX",
		RegSeq:     42,
		// No QQ or TG identity!
	}
	respTG := RenderBroadcastForPlatform("# 纪录快讯\n{{at_me}}\n{{paddock_name}}", PlatformTelegram, ev)
	if strings.Contains(respTG.Text, "{{at_me}}") || strings.Contains(respTG.Text, "@DriverX") || strings.Contains(respTG.Text, "\n\n") {
		t.Fatalf("expected missing identity {{at_me}} line removed cleanly without fallback @, got %q", respTG.Text)
	}
}

func TestQQSignatureAndValidationChallenge(t *testing.T) {
	secret := "shortsecret"
	sig := SignQQCallbackValidation(secret, "1700000000", "plain_xyz")
	if len(sig) != 128 {
		t.Fatalf("expected 64-byte ed25519 hex signature, got len %d", len(sig))
	}
	if !VerifyQQSignature(secret, "1700000000", sig, []byte("plain_xyz")) {
		t.Fatalf("expected VerifyQQSignature to validate matching timestamp+payload")
	}
	if VerifyQQSignature(secret, "1700000000", sig, []byte("tampered")) {
		t.Fatalf("expected tampered body to fail verification")
	}
}
