package service

import (
	"strings"
	"testing"
)

func TestFormatLiveryAuditDigest(t *testing.T) {
	// Empty
	gotEmpty := FormatLiveryAuditDigest(nil, nil)
	if gotEmpty != "涂装审核与问题反馈均已处理完毕，当前待审列表为空。" {
		t.Fatalf("unexpected empty digest: %q", gotEmpty)
	}

	// Only submissions
	gotSubs := FormatLiveryAuditDigest([]string{"2024 常规涂装", "原创赛博迈凯伦"}, nil)
	if strings.Contains(gotSubs, "当前待处理问题") {
		t.Fatalf("should omit issues section when empty: %q", gotSubs)
	}
	if !strings.Contains(gotSubs, "1. 2024 常规涂装") || !strings.Contains(gotSubs, "2. 原创赛博迈凯伦") {
		t.Fatalf("missing submission entries: %q", gotSubs)
	}

	// Only issues with >20 rune truncation
	longIssue := "一二三四五六七八九十一二三四五六七八九十超过二十个字的部分"
	gotIssues := FormatLiveryAuditDigest(nil, []string{longIssue})
	if strings.Contains(gotIssues, "当前待审涂装") {
		t.Fatalf("should omit submissions section when empty: %q", gotIssues)
	}
	wantTrunc := "1. 一二三四五六七八九十一二三四五六七八九十……"
	if !strings.Contains(gotIssues, wantTrunc) {
		t.Fatalf("expected truncated issue %q in %q", wantTrunc, gotIssues)
	}
}

func TestFormatWelcomeMessage(t *testing.T) {
	wantQQAt := "<qqbot-at-user id=\"OID123\" />\n欢迎加入 CAMDA 交流群，请查看我们的官方文档中心，获取最新安装、使用教程，先认真阅读文档再进行操作，复制链接到浏览器打开：\nhttps://paddock.takotsubo.cloud/docs\n\n如已知晓请直接发送“我知道了”4 个字消除新人提醒（无需 @ 机器人或回复此消息），累计 3 次未发送将会被踢出群聊，当前剩余次数：2"
	atResp := buildWelcomeResponse(PlatformQQ, "OID123", "", "", true, 2)
	if atResp.Text != wantQQAt {
		t.Fatalf("unexpected QQ @ welcome:\ngot:  %q\nwant: %q", atResp.Text, wantQQAt)
	}
	wantNonAt := "欢迎加入 CAMDA 交流群，请查看我们的官方文档中心，获取最新安装、使用教程，先认真阅读文档再进行操作，复制链接到浏览器打开：\nhttps://paddock.takotsubo.cloud/docs\n\n如已知晓请直接发送“我知道了”4 个字消除新人提醒（无需 @ 机器人或回复此消息），累计 3 次未发送将会被踢出群聊，当前剩余次数：1"
	nonAt := buildWelcomeResponse(PlatformQQ, "OID123", "", "", false, 1)
	if nonAt.Text != wantNonAt {
		t.Fatalf("unexpected QQ follow-up welcome:\ngot:  %q\nwant: %q", nonAt.Text, wantNonAt)
	}
	tgAt := buildWelcomeResponse(PlatformTelegram, "12345", "TestDriver", "test_drv", true, 2)
	if len(tgAt.Segments) == 0 || tgAt.Segments[0].Type != SegMention || tgAt.Segments[0].Text != "@test_drv" || !strings.HasPrefix(tgAt.Text, "@test_drv\n欢迎加入 CAMDA") {
		t.Fatalf("unexpected TG @ mention segment: %#v / %q", tgAt.Segments, tgAt.Text)
	}
}

func TestFormatWelcomeBlockedMessage(t *testing.T) {
	want := "您尚未对新人提醒作出回应，无法使用任何指令。\n\n欢迎加入 CAMDA 交流群，请查看我们的官方文档中心，获取最新安装、使用教程，先认真阅读文档再进行操作，复制链接到浏览器打开：\nhttps://paddock.takotsubo.cloud/docs\n\n如已知晓请直接发送“我知道了”4 个字消除新人提醒（无需 @ 机器人或回复此消息），累计 3 次未发送将会被踢出群聊，当前剩余次数：1"
	if got := formatWelcomeBlockedMessage(1); got != want {
		t.Fatalf("unexpected blocked welcome:\ngot:  %q\nwant: %q", got, want)
	}
}
