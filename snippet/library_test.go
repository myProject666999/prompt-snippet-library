package snippet

import (
	"errors"
	"strings"
	"testing"
)

func mustPublish(t *testing.T, l *Library, name, body string) int {
	t.Helper()
	v, err := l.Publish(name, body)
	if err != nil {
		t.Fatalf("Publish(%q) unexpected error: %v", name, err)
	}
	return v
}

func wantErrIs(t *testing.T, err error, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("want errors.Is(err, %v), got %v", target, err)
	}
}

// 验收主例：tone/header/legal/main 的展开、锁与带锁再展开。
func TestAcceptanceToneMain(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好") // tone@1
	mustPublish(t, l, "tone", "严谨") // tone@2
	mustPublish(t, l, "header", "你是<<tone>>的助手")
	mustPublish(t, l, "legal", "按<<tone@1>>口吻")
	mustPublish(t, l, "main", "<<header>>。请回答。<<legal>>")

	text, lock, err := l.Expand("main", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "你是严谨的助手。请回答。按友好口吻"
	if text != want {
		t.Fatalf("expand main = %q, want %q", text, want)
	}
	// 锁里有 header=1、legal=1、tone=2 三项。
	if len(lock.versions) != 3 {
		t.Fatalf("lock size = %d, want 3: %v", len(lock.versions), lock.versions)
	}
	for _, c := range []struct {
		n string
		v int
	}{
		{"header", 1}, {"legal", 1}, {"tone", 2},
	} {
		got, ok := lock.Version(c.n)
		if !ok || got != c.v {
			t.Fatalf("lock[%q] = (%d,%v), want %d", c.n, got, ok, c.v)
		}
	}

	// 发布 tone@3 = 活泼。
	mustPublish(t, l, "tone", "活泼")

	// 带旧锁：文本不变，tone 仍按锁里的 2。
	text2, lock2, err := l.Expand("main", 0, &lock)
	if err != nil {
		t.Fatal(err)
	}
	if text2 != want {
		t.Fatalf("locked expand = %q, want unchanged %q", text2, want)
	}
	if v, _ := lock2.Version("tone"); v != 2 {
		t.Fatalf("locked tone = %d, want 2", v)
	}

	// 不带锁：tone 跟随最新版 3。
	text3, _, err := l.Expand("main", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want3 := "你是活泼的助手。请回答。按友好口吻"
	if text3 != want3 {
		t.Fatalf("fresh expand = %q, want %q", text3, want3)
	}

	// Impact：tone 2->3 与 1->2，变化的都是 header 和 main，没有 legal。
	for _, pair := range [][2]int{{2, 3}, {1, 2}} {
		res, err := l.Impact("tone", pair[0], pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Errors) != 0 {
			t.Fatalf("impact %v unexpected errors: %v", pair, res.Errors)
		}
		if got := strings.Join(res.Changed, ","); got != "header,main" {
			t.Fatalf("impact tone %v changed = %q, want header,main", pair, got)
		}
	}
}

// 自环、相互引用、菱形与固定版本发布。
func TestCyclesAndPinning(t *testing.T) {
	l := New()
	mustPublish(t, l, "a", "基础")      // a@1
	mustPublish(t, l, "b", "借用<<a>>") // b@1

	// a@2 = 新字<<b>>：成环 a@2 -> b@1 -> a@2。
	_, err := l.Publish("a", "新字<<b>>")
	wantErrIs(t, err, ErrCycle)
	ce := &CycleError{}
	if !errors.As(err, &ce) {
		t.Fatalf("want *CycleError, got %T", err)
	}
	if got := pathString(ce); got != "a@2 -> b@1 -> a@2" {
		t.Fatalf("cycle path = %q", got)
	}
	if l.Snapshot().Versions("a") != 1 {
		t.Fatalf("rejected publish left a versions = %d, want 1", l.Snapshot().Versions("a"))
	}

	// a@2 = 新字<<a@1>>：固定到自己的旧版，成功。
	mustPublish(t, l, "a", "新字<<a@1>>")
	if text, _, err := l.Expand("a", 0, nil); err != nil || text != "新字基础" {
		t.Fatalf("expand a = %q, %v", text, err)
	}
	// b 引用的是最新版 a，因此展开得到“借用新字基础”。
	if text, _, err := l.Expand("b", 0, nil); err != nil || text != "借用新字基础" {
		t.Fatalf("expand b = %q, %v", text, err)
	}

	// 自引用片段：name@1 -> name@1。
	_, err = l.Publish("self", "<<self>>")
	wantErrIs(t, err, ErrCycle)
	if errors.As(err, &ce); pathString(ce) != "self@1 -> self@1" {
		t.Fatalf("self cycle path = %q", pathString(ce))
	}
}

// 菱形引用不是循环，两条路径各展开一次。
func TestDiamondIsNotCycle(t *testing.T) {
	l := New()
	mustPublish(t, l, "base", "底")
	mustPublish(t, l, "left", "左<<base>>")
	mustPublish(t, l, "right", "右<<base>>")
	mustPublish(t, l, "top", "<<left>><<right>>")
	text, _, err := l.Expand("top", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text != "左底右底" {
		t.Fatalf("diamond expand = %q", text)
	}
}

// 转义与全角冒号示例。
func TestEscaping(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好") // tone@1
	mustPublish(t, l, "tone", "严谨") // tone@2
	// 正文含：全角冒号、反斜杠转义的 <<tone>>、固定到 tone@2 的真引用。
	body := "示例写法：\\<<tone>>和<<tone@2>>"
	mustPublish(t, l, "demo", body)
	text, _, err := l.Expand("demo", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "示例写法：<<tone>>和严谨"
	if text != want {
		t.Fatalf("escape expand = %q, want %q", text, want)
	}
}

// 语法、名称、缺失错误及“不占用版本号”。
func TestRejections(t *testing.T) {
	l := New()

	// 名称不合法：名称错误，不占版本号。
	for _, bad := range []string{"", "UPPER", "a.b", "a b", "中"} {
		if _, err := l.Publish(bad, "x"); !errors.Is(err, ErrName) {
			t.Fatalf("name %q: want ErrName, got %v", bad, err)
		}
	}
	mustPublish(t, l, "ok", "first") // 应拿到版本 1。
	if v := l.Snapshot().Versions("ok"); v != 1 {
		t.Fatalf("ok versions = %d", v)
	}

	// 语法错误：缺结尾 >>、引用名不合法、@ 后非正整数。
	for _, body := range []string{
		"<<ok",
		"<<OK>>",
		"<<ok.b>>",
		"<<ok@>>",
		"<<ok@0>>",
		"<<ok@-1>>",
		"<<ok@1x>>",
		"<<ok@01>>",
	} {
		if _, err := l.Publish("ok", body); !errors.Is(err, ErrSyntax) {
			t.Fatalf("body %q: want ErrSyntax, got %v", body, err)
		}
	}
	if v := l.Snapshot().Versions("ok"); v != 1 {
		t.Fatalf("syntax failures consumed versions: %d", v)
	}

	// 缺失：不带版本号与固定不存在的版本，错误里带名称与版本。
	_, err := l.Publish("ok", "<<missing>>")
	me := &MissingError{}
	wantErrIs(t, err, ErrMissing)
	if !errors.As(err, &me) || me.Name != "missing" || me.Version != 0 {
		t.Fatalf("missing err = %#v", err)
	}
	_, err = l.Publish("ok", "<<ok@9>>")
	wantErrIs(t, err, ErrMissing)
	if !errors.As(err, &me) || me.Name != "ok" || me.Version != 9 {
		t.Fatalf("missing version err = %#v", err)
	}
	if v := l.Snapshot().Versions("ok"); v != 1 {
		t.Fatalf("missing failures consumed versions: %d", v)
	}
}

// 同正文重复发布仍是新版本；空正文展开为空串。
func TestDuplicateAndEmpty(t *testing.T) {
	l := New()
	v1 := mustPublish(t, l, "s", "相同")
	v2 := mustPublish(t, l, "s", "相同")
	if v1 != 1 || v2 != 2 {
		t.Fatalf("versions = %d,%d", v1, v2)
	}
	v := mustPublish(t, l, "empty", "")
	if v != 1 {
		t.Fatalf("empty version = %d", v)
	}
	text, lock, err := l.Expand("empty", 0, nil)
	if err != nil || text != "" || len(lock.versions) != 0 {
		t.Fatalf("empty expand = %q lock=%v err=%v", text, lock.versions, err)
	}
}

// Impact 的错误项：w/x 例。
func TestImpactErrorItems(t *testing.T) {
	l := New()
	mustPublish(t, l, "w", "甲")      // w@1
	mustPublish(t, l, "x", "乙<<w>>") // x@1
	mustPublish(t, l, "x", "丙")      // x@2
	mustPublish(t, l, "w", "丁<<x>>") // w@2（此时 x 最新为 2）

	text, _, err := l.Expand("w", 0, nil)
	if err != nil || text != "丁丙" {
		t.Fatalf("expand w = %q, %v", text, err)
	}

	res, err := l.Impact("x", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changed) != 0 {
		t.Fatalf("changed = %v, want empty", res.Changed)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("errors = %v, want 1 item", res.Errors)
	}
	ie := res.Errors[0]
	if ie.Name != "w" {
		t.Fatalf("error item name = %q, want w", ie.Name)
	}
	if !errors.Is(ie, ErrCycle) {
		t.Fatalf("impact error not ErrCycle: %v", ie)
	}
	if got := pathString(ie.Cycle); got != "w@2 -> x@1 -> w@2" {
		t.Fatalf("impact cycle path = %q", got)
	}

	// p 或 q 不是已有版本：整个调用返回缺失错误。
	if _, err := l.Impact("x", 1, 9); !errors.Is(err, ErrMissing) {
		t.Fatalf("bad q: %v", err)
	}
	if _, err := l.Impact("nope", 1, 2); !errors.Is(err, ErrMissing) {
		t.Fatalf("bad x: %v", err)
	}
}

// 循环路径取“按正文引用顺序深度优先遇到的第一个重复”。
func TestCyclePathOrdering(t *testing.T) {
	l := New()
	mustPublish(t, l, "ma", "底")
	mustPublish(t, l, "mc", "丙<<ma>>")
	mustPublish(t, l, "md", "丁<<ma>>")
	mustPublish(t, l, "mb", "乙<<mc>>")

	// ma@2 先引用 mb：路径绕 mc 回到 ma。
	_, err := l.Publish("ma", "<<mb>><<md>>")
	ce := &CycleError{}
	wantErrIs(t, err, ErrCycle)
	if !errors.As(err, &ce) || pathString(ce) != "ma@2 -> mb@1 -> mc@1 -> ma@2" {
		t.Fatalf("path1 = %v", err)
	}

	// 改成先 md 再 mb：路径短得多。
	_, err = l.Publish("ma", "<<md>><<mb>>")
	wantErrIs(t, err, ErrCycle)
	if !errors.As(err, &ce) || pathString(ce) != "ma@2 -> md@1 -> ma@2" {
		t.Fatalf("path2 = %v", err)
	}
	if l.Snapshot().Versions("ma") != 1 {
		t.Fatal("ma should still have 1 version after two rejections")
	}
}

// Snapshot 的展开不受之后发布影响。
func TestSnapshotIsolation(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好")
	mustPublish(t, l, "greet", "你好<<tone>>")
	before := l.Snapshot()
	b1, _, err := before.Expand("greet", 0, nil)
	if err != nil || b1 != "你好友好" {
		t.Fatalf("before = %q, %v", b1, err)
	}
	mustPublish(t, l, "tone", "严谨")
	after := l.Snapshot()

	// 旧视图不变，新视图跟随最新版。
	b2, _, err := before.Expand("greet", 0, nil)
	if err != nil || b2 != "你好友好" {
		t.Fatalf("snapshot drifted: %q, %v", b2, err)
	}
	a1, _, err := after.Expand("greet", 0, nil)
	if err != nil || a1 != "你好严谨" {
		t.Fatalf("new snapshot = %q, %v", a1, err)
	}
	if before.Versions("tone") != 1 || after.Versions("tone") != 2 {
		t.Fatal("snapshot version counts wrong")
	}
}

// 显式版本展开（ver>0）与锁不补无关名称。
func TestPinnedExpandAndLockScope(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好")
	mustPublish(t, l, "tone", "严谨")
	mustPublish(t, l, "greet", "<<tone@1>>")
	text, lock, err := l.Expand("greet", 0, nil)
	if err != nil || text != "友好" {
		t.Fatalf("pinned expand = %q, %v", text, err)
	}
	if len(lock.versions) != 0 {
		t.Fatalf("pinned ref must not enter lock: %v", lock.versions)
	}
	// 指定版本展开 greet@1。
	text, _, err = l.Expand("greet", 1, nil)
	if err != nil || text != "友好" {
		t.Fatalf("explicit version = %q, %v", text, err)
	}
	if _, _, err = l.Expand("greet", 9, nil); !errors.Is(err, ErrMissing) {
		t.Fatalf("bad version: %v", err)
	}
}

// 旧锁里没有的新引用取最新并补进新锁；锁只含本次用到的名称。
func TestLockAddsNewNames(t *testing.T) {
	l := New()
	mustPublish(t, l, "a", "甲")
	mustPublish(t, l, "b", "乙")
	mustPublish(t, l, "host", "<<a>>")
	_, old, err := l.Expand("host", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustPublish(t, l, "host", "<<a>><<b>>")
	_, lock, err := l.Expand("host", 0, &old)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := lock.Version("a"); v != 1 {
		t.Fatalf("a = %d", v)
	}
	if v, ok := lock.Version("b"); !ok || v != 1 {
		t.Fatalf("b missing from new lock: %d,%v", v, ok)
	}
}

// 大规模：l0..l40，每层引用两次上一层；展开长度 2^21-1，锁 20 项。
func TestDeepChainScale(t *testing.T) {
	l := New()
	mustPublish(t, l, "l0", "叶")
	for i := 1; i <= 40; i++ {
		prev := "l" + itoa(i-1)
		cur := "l" + itoa(i)
		body := "节<<" + prev + ">><<" + prev + ">>"
		mustPublish(t, l, cur, body)
	}
	text, lock, err := l.Expand("l20", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(text)); n != 2097151 {
		t.Fatalf("l20 length = %d, want 2097151", n)
	}
	if len(lock.versions) != 20 {
		t.Fatalf("lock size = %d, want 20", len(lock.versions))
	}
	for i := 0; i < 20; i++ {
		n := "l" + itoa(i)
		if v, ok := lock.Version(n); !ok || v != 1 {
			t.Fatalf("lock %s = %d,%v", n, v, ok)
		}
	}
	if _, ok := lock.Version("l20"); ok {
		t.Fatal("root must not appear in lock")
	}
}

func pathString(ce *CycleError) string {
	parts := make([]string, len(ce.Path))
	for i, n := range ce.Path {
		parts[i] = n.String()
	}
	return strings.Join(parts, " -> ")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
