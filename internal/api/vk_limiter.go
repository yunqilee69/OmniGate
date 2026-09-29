package api

import (
	"sync"
	"time"
)

// vkLimiter 虚拟密钥的进程内限流：每小时请求数（对齐墙钟）+ 并发在飞数。
//
// 两者都不落库。旧的 RPM 曾经按请求读写 SQLite，每请求一次 SELECT 加一次 UPSERT，
// 且清理从未被生产代码调用、表会无限增长；改为进程内计数后请求路径零 DB 开销。
// 窗口状态是瞬时数据：进程重启即重置，多实例各自计数。
type vkLimiter struct {
	mu       sync.Mutex
	now      func() time.Time
	hour     int64           // 当前窗口键（unix 秒对齐到小时）
	counts   map[int64]int64 // vkID → 当前小时内已放行的请求数
	inflight map[int64]int64 // vkID → 正在处理的请求数
}

func newVKLimiter() *vkLimiter {
	return &vkLimiter{
		now:      time.Now,
		counts:   make(map[int64]int64),
		inflight: make(map[int64]int64),
	}
}

// rolloverLocked 跨入新的一小时窗口时清空全部计数（窗口对齐墙钟，所有密钥同步重置）。
// 并发槽不随窗口清零：在飞请求还占着，清掉会让并发上限失效。
func (l *vkLimiter) rolloverLocked(now time.Time) {
	h := now.Unix() / 3600 * 3600
	if h != l.hour {
		l.hour = h
		clear(l.counts)
	}
}

// allowRPH 检查该密钥在当前小时是否仍有请求配额；limit<=0 表示不限。
// 只读检查不计数——计数由请求放行后调用 recordRPH 完成
// （被这道限制拒绝的请求不占配额；通过之后即使上游失败也计数）。
func (l *vkLimiter) allowRPH(vkID, limit int64) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rolloverLocked(l.now())
	return l.counts[vkID] < limit
}

// recordRPH 记录一次该密钥已放行的请求。
func (l *vkLimiter) recordRPH(vkID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rolloverLocked(l.now())
	l.counts[vkID]++
}

// acquire 占用一个并发槽。limit<=0 表示不限，返回的释放函数仍可安全调用。
// 被拒绝时 ok 为 false，调用方不得再调用释放函数。
func (l *vkLimiter) acquire(vkID, limit int64) (release func(), ok bool) {
	noop := func() {}
	if limit <= 0 {
		return noop, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight[vkID] >= limit {
		return nil, false
	}
	l.inflight[vkID]++
	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		l.inflight[vkID]--
		if l.inflight[vkID] <= 0 {
			delete(l.inflight, vkID)
		}
	}, true
}
