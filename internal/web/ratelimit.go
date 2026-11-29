package web

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// loginLimiter 按来源 IP 限制密码 / 初始化令牌的失败尝试。
// 只信任 RemoteAddr：X-Forwarded-For 可被伪造。放在反向代理后时所有请求共用代理 IP，
// 效果退化为全局限流，对单用户面板可以接受。
type loginLimiter struct {
	mu   sync.Mutex
	ips  map[string]*attempts
	now  func() time.Time
	free int // 免锁定的失败次数
}

type attempts struct {
	fails int
	until time.Time // 锁定截止时间
	last  time.Time
}

const (
	limiterMaxLock = time.Hour
	limiterForget  = 24 * time.Hour // 超过该时长没有失败则清除记录
)

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{ips: map[string]*attempts{}, now: time.Now, free: 5}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// blocked 返回该 IP 还需等待的时长；0 表示可以尝试。
func (l *loginLimiter) blocked(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.ips[ip]
	if a == nil {
		return 0
	}
	return max(a.until.Sub(l.now()), 0)
}

// fail 记录一次失败：超过免锁定次数后按 1、2、4…分钟指数锁定，最长 1 小时。
func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.prune(now)
	a := l.ips[ip]
	if a == nil {
		a = &attempts{}
		l.ips[ip] = a
	}
	a.fails++
	a.last = now
	if over := a.fails - l.free; over > 0 {
		lock := limiterMaxLock
		if over <= 6 { // 2^6 分钟已超过上限
			lock = min(time.Duration(1<<(over-1))*time.Minute, limiterMaxLock)
		}
		a.until = now.Add(lock)
	}
}

func (l *loginLimiter) success(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.ips, ip)
}

// prune 清理长期无失败的记录，防止被大量来源 IP 撑大内存。调用方须持有锁。
func (l *loginLimiter) prune(now time.Time) {
	if len(l.ips) < 1024 {
		return
	}
	for ip, a := range l.ips {
		if now.Sub(a.last) > limiterForget && now.After(a.until) {
			delete(l.ips, ip)
		}
	}
}
