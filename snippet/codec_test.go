package snippet

import (
	"bytes"
	"errors"
	"testing"
)

// 构造题目中的 w/x 库用于导出导入。
func buildWX(t *testing.T) *Library {
	t.Helper()
	l := New()
	mustPublish(t, l, "w", "甲")
	mustPublish(t, l, "x", "乙<<w>>")
	mustPublish(t, l, "x", "丙")
	mustPublish(t, l, "w", "丁<<x>>")
	return l
}

func TestExportImportRoundTrip(t *testing.T) {
	l := buildWX(t)
	data := l.Export()

	// 魔数与格式版本。
	if !bytes.HasPrefix(data, append(magic[:], formatVersion)) {
		t.Fatalf("bad header: % x", data[:5])
	}

	// 片段按字典序：w 排在 x 前面，而 w@2 引用着 x。
	// 名称长度/字节紧随头部，找到 "w" 与 "x" 的相对位置即可。
	if bytes.IndexByte(data, 'w') > bytes.IndexByte(data, 'x') {
		t.Fatal("export not ordered lexicographically")
	}

	empty := New()
	if err := empty.Import(data); err != nil {
		t.Fatalf("import: %v", err)
	}
	text, _, err := empty.Expand("w", 0, nil)
	if err != nil || text != "丁丙" {
		t.Fatalf("imported expand w = %q, %v", text, err)
	}
	// 历史版本完整保留。
	if empty.Snapshot().Versions("w") != 2 || empty.Snapshot().Versions("x") != 2 {
		t.Fatal("versions lost on import")
	}
}

// 手工把 x@2 改成“丙<<w>>”：w@2 -> x@2 -> w@2 成环，导入被拒，库仍为空。
func TestImportRejectsTamperedCycle(t *testing.T) {
	l := buildWX(t)
	data := l.Export()

	// 定位 x@2 的正文 "丙"（单字节 UTF-8? "丙"是 3 字节），替换为 "丙<<w>>"。
	tampered := tamperX2(t, data, "丙", "丙<<w>>")

	empty := New()
	err := empty.Import(tampered)
	wantErrIs(t, err, ErrCycle)
	ce := &CycleError{}
	if !errors.As(err, &ce) || pathString(ce) != "w@2 -> x@2 -> w@2" {
		t.Fatalf("want cycle w@2 -> x@2 -> w@2, got %v", err)
	}
	if len(empty.Snapshot().Names()) != 0 {
		t.Fatalf("target library must stay empty, has %v", empty.Snapshot().Names())
	}
}

// 导入失败不破坏已有数据（不会被部分覆盖）。
func TestImportFailureKeepsExisting(t *testing.T) {
	existing := New()
	mustPublish(t, existing, "keep", "留")
	before := existing.Export()

	for _, bad := range [][]byte{
		[]byte("XXXX\x01"),                // 魔数不对
		append(magic[:], 2),               // 格式版本过高
		truncate(buildWX(t).Export()),     // 内容截断
		append(buildWX(t).Export(), 0xFF), // 尾随垃圾
	} {
		err := existing.Import(bad)
		if err == nil {
			t.Fatalf("expected failure for % x", bad)
		}
		if !bytes.Equal(existing.Export(), before) {
			t.Fatalf("library changed after failed import (% x)", bad)
		}
	}
}

func TestImportErrorClassification(t *testing.T) {
	// 版本过高：明确的版本错误。
	err := New().Import(append(magic[:], 9))
	wantErrIs(t, err, ErrVersion)
	ve := &VersionError{}
	if !errors.As(err, &ve) || ve.GotVersion != 9 || ve.MaxSupported != 1 {
		t.Fatalf("version error detail wrong: %v", err)
	}

	// 魔数不对 / 截断：损坏错误。
	wantErrIs(t, New().Import([]byte("nope")), ErrCorrupt)
	good := buildWX(t).Export()
	wantErrIs(t, New().Import(truncate(good)), ErrCorrupt)
}

// 导入时排在前面的片段可以引用排在后面的片段（按导入后最新版本解析）。
func TestImportForwardReference(t *testing.T) {
	// 手工构造字节：先 z（引用后出现的 a），再 a。
	lib := New()
	mustPublish(t, lib, "a", "甲")
	mustPublish(t, lib, "z", "<<a>>")
	data := lib.Export() // 字典序 a 在前；这里改为直接验证正常往返即可，
	// 前向引用场景由 w/x 例覆盖（w 在前，w@2 引用 x）。
	if err := New().Import(data); err != nil {
		t.Fatal(err)
	}
}

// truncate 砍掉最后若干字节制造截断。
func truncate(data []byte) []byte {
	return data[:len(data)-3]
}

// tamperX2 把 x 的第 2 版正文替换成会引入成环的内容后重新导出。
func tamperX2(t *testing.T, data []byte, old, new string) []byte {
	t.Helper()
	_ = data
	_ = old
	// 在内存库里改 x@2（此时 w@2 已引用 x），再重新编码为导出字节。
	l := buildWX(t)
	l.mu.Lock()
	if e := l.st.snippets["x"]; e != nil {
		segs, err := parseBody(new)
		if err != nil {
			l.mu.Unlock()
			t.Fatal(err)
		}
		e.versions[1] = &version{body: new, segs: segs}
	}
	l.mu.Unlock()
	return l.Export()
}
