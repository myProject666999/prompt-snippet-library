package snippet

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

// 多个协程同时对同一名称 Publish：版本号互不相同，最终版本数等于成功调用数。
func TestConcurrentPublishSameName(t *testing.T) {
	l := New()
	const n = 50
	var wg sync.WaitGroup
	results := make([]int, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // 同时放行，制造竞争。
			results[i], errs[i] = l.Publish("s", "正文"+itoa(i))
		}(i)
	}
	close(start)
	wg.Wait()

	seen := map[int]bool{}
	success := 0
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("publish %d failed: %v", i, errs[i])
		}
		if seen[results[i]] {
			t.Fatalf("duplicate version %d", results[i])
		}
		seen[results[i]] = true
		success++
	}
	if got := l.Snapshot().Versions("s"); got != success {
		t.Fatalf("versions = %d, successes = %d", got, success)
	}
}

// 精确交错：ca/cb 各自 v1 后，两个协程发布互相引用的 v2，
// 都通过检查并停在写入之前，再各自写入。不能两次都成功。
func TestConcurrentMutualPublish(t *testing.T) {
	l := New()
	mustPublish(t, l, "ca", "甲")
	mustPublish(t, l, "cb", "乙")

	proceed := make(chan struct{})
	var arrived sync.WaitGroup
	arrived.Add(2)
	l.preCommit = func(name string, ver int) {
		// 两个候选都到达提交点后，才一起放行，模拟“都通过检查、停在写入之前”。
		arrived.Done()
		<-proceed
	}

	type pubResult struct {
		ver int
		err error
	}
	res := make([]pubResult, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		res[0].ver, res[0].err = l.Publish("ca", "<<cb>>")
	}()
	go func() {
		defer wg.Done()
		res[1].ver, res[1].err = l.Publish("cb", "<<ca>>")
	}()

	arrived.Wait() // 双方都已通过校验、卡在提交点。
	close(proceed)
	wg.Wait()

	var okName, failName string
	var okRes, failRes pubResult
	if res[0].err == nil && res[1].err != nil {
		okName, failName, okRes, failRes = "ca", "cb", res[0], res[1]
	} else if res[1].err == nil && res[0].err != nil {
		okName, failName, okRes, failRes = "cb", "ca", res[1], res[0]
	} else {
		t.Fatalf("expected exactly one success, got %+v / %+v", res[0], res[1])
	}

	if okRes.ver != 2 {
		t.Fatalf("winner %s version = %d, want 2", okName, okRes.ver)
	}
	wantErrIs(t, failRes.err, ErrCycle)
	ce := &CycleError{}
	if !errors.As(failRes.err, &ce) {
		t.Fatalf("failure not a cycle error: %v", failRes.err)
	}
	// 路径从失败者自己的新版本出发，经对方 v2 回到自己。
	wantPath := fmt.Sprintf("%s@2 -> %s@2 -> %s@2", failName, okName, failName)
	if got := pathString(ce); got != wantPath {
		t.Fatalf("cycle path = %q, want %q", got, wantPath)
	}
	if l.Snapshot().Versions(failName) != 1 {
		t.Fatalf("rejected %s should keep 1 version", failName)
	}
	if l.Snapshot().Versions(okName) != 2 {
		t.Fatalf("accepted %s should have 2 versions", okName)
	}

	// 此后两个片段都能成功展开。
	for _, n := range []string{"ca", "cb"} {
		if _, _, err := l.Expand(n, 0, nil); err != nil {
			t.Fatalf("expand %s after race: %v", n, err)
		}
	}
}

// Expand 与 Publish 并发：每次展开要么完全看到发布前、要么完全看到发布后的状态，
// 绝不报错，也不会看到“半成品”（文本长度只能是两个合法值之一）。
func TestExpandLinearizability(t *testing.T) {
	l := New()
	mustPublish(t, l, "tone", "友好")
	mustPublish(t, l, "greet", "你好<<tone>>")

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 发布者：不断为 tone 追加版本（正文长度固定，只改一个字）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		words := []string{"友好", "严谨", "活泼", "沉稳"}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				if _, err := l.Publish("tone", words[i%len(words)]); err != nil {
					t.Errorf("publish: %v", err)
					return
				}
			}
		}
	}()

	// 展开者：greet 的展开永远是“你好”加某个已发布的 tone 正文。
	valid := map[string]bool{
		"你好友好": true, "你好严谨": true,
		"你好活泼": true, "你好沉稳": true,
	}
	for i := 0; i < 2000; i++ {
		text, _, err := l.Expand("greet", 0, nil)
		if err != nil {
			t.Fatalf("expand errored mid-flight: %v", err)
		}
		if !valid[text] {
			t.Fatalf("torn read: %q", text)
		}
	}
	close(stop)
	wg.Wait()
}

// Snapshot 在并发发布下保持稳定。
func TestSnapshotConcurrentStable(t *testing.T) {
	l := New()
	mustPublish(t, l, "a", "甲")
	snap := l.Snapshot()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = l.Publish("a", "版"+itoa(i))
		}(i)
	}
	wg.Wait()

	if snap.Versions("a") != 1 {
		t.Fatal("snapshot observed later publishes")
	}
	if got, _, err := snap.Expand("a", 0, nil); err != nil || got != "甲" {
		t.Fatalf("snapshot content drifted: %q, %v", got, err)
	}
}
