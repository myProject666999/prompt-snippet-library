package snippet

import (
	"errors"
	"testing"
)

// 转义与孤立 >> 的逐字节语义。
func TestParserEscapeDetails(t *testing.T) {
	bodies := []string{
		`a\<<b>>c`, // 反斜杠转义 <<，随后 b>>c 为普通文字
		`\<<x>>`,   // 整段被转义吞掉，留下普通文字 x>>
		`a\b`,      // 反斜杠不紧跟 <<：反斜杠是普通字符
		`<<a>> tail >>`,
		`\`,
	}
	l := New()
	mustPublish(t, l, "a", "甲")
	mustPublish(t, l, "b", "乙")
	mustPublish(t, l, "x", "丙")

	text, _, err := l.Expand(publishLit(t, l, bodies[0]), 0, nil)
	if err != nil || text != "a<<b>>c" {
		t.Fatalf("case0 = %q, %v", text, err)
	}
	text, _, err = l.Expand(publishLit(t, l, bodies[1]), 0, nil)
	if err != nil || text != "<<x>>" {
		t.Fatalf("case1 = %q, %v", text, err)
	}
	text, _, err = l.Expand(publishLit(t, l, bodies[2]), 0, nil)
	if err != nil || text != `a\b` {
		t.Fatalf("case2 = %q, %v", text, err)
	}
	text, _, err = l.Expand(publishLit(t, l, bodies[3]), 0, nil)
	if err != nil || text != "甲 tail >>" {
		t.Fatalf("case3 = %q, %v", text, err)
	}
	text, _, err = l.Expand(publishLit(t, l, bodies[4]), 0, nil)
	if err != nil || text != `\` {
		t.Fatalf("case4 = %q, %v", text, err)
	}
}

func publishLit(t *testing.T, l *Library, body string) string {
	t.Helper()
	name := "lit" + itoa(len(l.Snapshot().Names()))
	mustPublish(t, l, name, body)
	return name
}

// Impact：间接引用计入、固定版本隔离、文字未变不计入。
func TestImpactIndirectAndPinned(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好")
	mustPublish(t, l, "mid", "口吻<<tone>>")      // 间接引用 tone
	mustPublish(t, l, "pinned", "固定<<tone@1>>") // 固定旧版，永不随假设变化
	mustPublish(t, l, "unrelated", "无关")        // 不引用 tone
	mustPublish(t, l, "same", "<<tone>>")
	mustPublish(t, l, "tone", "友好") // tone@2 文字与 @1 相同
	mustPublish(t, l, "tone", "严谨") // tone@3 才真正变化

	res, err := l.Impact("tone", 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range res.Changed {
		got[n] = true
	}
	if !got["mid"] || !got["same"] {
		t.Fatalf("indirect refs missing: %v", res.Changed)
	}
	if got["pinned"] {
		t.Fatal("pinned ref must not change")
	}
	if got["unrelated"] || got["tone"] {
		t.Fatalf("unrelated/self included: %v", res.Changed)
	}
	// 字典序。
	for i := 1; i < len(res.Changed); i++ {
		if res.Changed[i-1] > res.Changed[i] {
			t.Fatal("changed list not sorted")
		}
	}

	// 1->2：tone 文字没变，所有展开结果都不变。
	res2, err := l.Impact("tone", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Changed) != 0 || len(res2.Errors) != 0 {
		t.Fatalf("identical text should change nothing: %+v", res2)
	}
}

// 五类（加名称共六类）哨兵都能被 errors.Is 辨认。
func TestErrorSentinels(t *testing.T) {
	l := New()
	_, err := l.Publish("Bad", "x")
	wantErrIs(t, err, ErrName)

	mustPublish(t, l, "ok", "x")
	_, err = l.Publish("ok", "<<ok@0>>")
	wantErrIs(t, err, ErrSyntax)

	_, err = l.Publish("ok", "<<ghost>>")
	wantErrIs(t, err, ErrMissing)

	_, err = l.Publish("ok", "<<ok>>")
	wantErrIs(t, err, ErrCycle)

	wantErrIs(t, New().Import(append(magic[:], 7)), ErrVersion)
	wantErrIs(t, New().Import([]byte("garbage")), ErrCorrupt)

	// 循环错误能取出路径。
	var ce *CycleError
	_, err = l.Publish("loop", "<<loop>>")
	if !errors.As(err, &ce) || len(ce.Nodes()) != 2 || ce.Nodes()[0].Name != "loop" {
		t.Fatalf("cycle nodes: %v", err)
	}
}

// 被拒绝的发布不占版本号，下一次发布拿到同一个号。
func TestRejectedReusesVersion(t *testing.T) {
	l := New()
	mustPublish(t, l, "s", "一")
	for i := 0; i < 3; i++ {
		if _, err := l.Publish("s", "<<s>>"); !errors.Is(err, ErrCycle) {
			t.Fatalf("iter %d: %v", i, err)
		}
	}
	if v := mustPublish(t, l, "s", "二"); v != 2 {
		t.Fatalf("after rejections version = %d, want 2", v)
	}
}
