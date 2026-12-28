package balancers

import (
	"fmt"
	"sync"
	"time"
)

type State int

const (
	StateClosed   State = iota // 正常运行
	StateOpen                  // 熔断触发
	StateHalfOpen              // 探测恢复
)

type Node struct {
	mu           sync.Mutex
	state        State     // 熔断状态
	failCount    int       // 失败次数
	successCount int       // 成功次数
	expiry       time.Time // 冷却结束时间
}

func (n *Node) Reset(state State) {
	n.state = state
	n.failCount = 0
	n.successCount = 0
}

var (
	nodesMu sync.RWMutex
	nodes   = make(map[uint]*Node)

	MaxFailures = 5                // 最多失败次数
	SleepWindow = 60 * time.Second // 冷却时间
	MaxRequests = 2                // HalfOpen 成功次数达到此值即恢复，失败一次立即重新熔断
)

func getNode(key uint) *Node {
	nodesMu.RLock()
	node := nodes[key]
	nodesMu.RUnlock()
	return node
}

// initNode 竞争创建时双检，保证同一 key 全局只有一个 Node 实例。
func initNode(key uint) *Node {
	nodesMu.Lock()
	defer nodesMu.Unlock()
	if node, ok := nodes[key]; ok {
		return node
	}
	node := &Node{state: StateClosed}
	nodes[key] = node
	return node
}

type Breaker struct {
	Balancer
}

// BalancerWrapperBreaker 按请求包装；构造刻意不做全量扫描（全局锁会串行化
// 全进程请求），Open 剔除与冷却到期迁移都延迟到 Pop 命中该节点时进行。
func BalancerWrapperBreaker(balancer Balancer) *Breaker {
	return &Breaker{Balancer: balancer}
}

// Skip removes an ineligible candidate for this request only. Local admission
// and per-tier limits are not evidence that the entire route is unhealthy.
func Skip(b Balancer, key uint) {
	if breaker, ok := b.(*Breaker); ok {
		b = breaker.Balancer
	}
	b.Delete(key)
}

// Pop 跳过熔断中的节点：冷却到期的 Open 在锁内迁移为 HalfOpen 并放行探测。
func (b *Breaker) Pop() (uint, error) {
	var skipped map[uint]struct{}
	for {
		key, err := b.Balancer.Pop()
		if err != nil {
			return 0, err
		}
		if transition(key, probe) {
			return key, nil
		}
		if skipped == nil {
			skipped = make(map[uint]struct{})
		}
		if _, seen := skipped[key]; seen {
			// 底层未按约定在 Delete 后缩小候选池，终止避免死循环
			return 0, fmt.Errorf("all candidate nodes are in open state")
		}
		skipped[key] = struct{}{}
		// 只移出本次调度，不计入失败
		b.Balancer.Delete(key)
	}
}

type breakerEvent uint8

const (
	probe breakerEvent = iota
	failure
	success
)

func transition(key uint, event breakerEvent) bool {
	n := getNode(key)
	if n == nil {
		if event != probe {
			return false
		}
		n = initNode(key)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	switch event {
	case probe:
		if n.state == StateOpen && n.expiry.Before(time.Now()) {
			n.Reset(StateHalfOpen)
		}
	case failure:
		n.failCount++
		if n.state == StateHalfOpen || (n.state == StateClosed && n.failCount >= MaxFailures) {
			n.Reset(StateOpen)
			n.expiry = time.Now().Add(SleepWindow)
		}
	case success:
		switch n.state {
		case StateClosed:
			n.failCount = 0
		case StateHalfOpen:
			n.successCount++
			if n.successCount >= MaxRequests {
				n.Reset(StateClosed)
			}
		}
	}
	return n.state != StateOpen
}

func (b *Breaker) Delete(key uint) {
	b.RecordFailure(key)
	b.Balancer.Delete(key)
}

func (b *Breaker) Reduce(key uint) {
	b.RecordFailure(key)
	b.Balancer.Reduce(key)
}

// RecordFailure updates route health without changing the current request's
// candidates. A terminal stream failure can only affect future requests.
func (b *Breaker) RecordFailure(key uint) {
	transition(key, failure)
}

func (b *Breaker) Success(key uint) {
	transition(key, success)
	b.Balancer.Success(key)
}
