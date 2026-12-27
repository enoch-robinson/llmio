package balancers

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type spyBalancer struct {
	keys      []uint
	popErr    error
	deletes   []uint
	reduces   []uint
	successes []uint
}

func (s *spyBalancer) Pop() (uint, error) {
	if len(s.keys) == 0 {
		return 0, s.popErr
	}
	key := s.keys[0]
	s.keys = s.keys[1:]
	return key, nil
}

func (s *spyBalancer) Delete(key uint) {
	s.deletes = append(s.deletes, key)
}

func (s *spyBalancer) Reduce(key uint) {
	s.reduces = append(s.reduces, key)
}

func (s *spyBalancer) Success(key uint) {
	s.successes = append(s.successes, key)
}

func (s *spyBalancer) Empty() bool { return false }

func setupBreaker(t testing.TB, window time.Duration) {
	t.Helper()
	nodesMu.Lock()
	oldNodes := nodes
	nodes = make(map[uint]*Node)
	nodesMu.Unlock()
	failures, sleep, requests := MaxFailures, SleepWindow, MaxRequests
	MaxFailures, SleepWindow, MaxRequests = 3, window, 2
	t.Cleanup(func() {
		nodesMu.Lock()
		nodes = oldNodes
		nodesMu.Unlock()
		MaxFailures, SleepWindow, MaxRequests = failures, sleep, requests
	})
}

func checkNode(t *testing.T, key uint, state State, failures, successes int) time.Time {
	t.Helper()
	n := getNode(key)
	if n == nil {
		t.Fatalf("node %d not initialized", key)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state != state || n.failCount != failures || n.successCount != successes {
		t.Fatalf("node %d: state=%d failures=%d successes=%d, want %d/%d/%d",
			key, n.state, n.failCount, n.successCount, state, failures, successes)
	}
	return n.expiry
}

func TestBreakerWrapperDoesNotScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  State
		expiry time.Time
	}{
		{"open 未过期不剔除", StateOpen, time.Now().Add(time.Hour)},
		{"open 已过期不迁移", StateOpen, time.Now().Add(-time.Hour)},
		{"halfopen 不动", StateHalfOpen, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupBreaker(t, 200*time.Millisecond)
			nodes[1] = &Node{state: tc.state, expiry: tc.expiry}
			spy := &spyBalancer{keys: []uint{1}}
			BalancerWrapperBreaker(spy)
			if len(spy.deletes) != 0 || checkNode(t, 1, tc.state, 0, 0) != tc.expiry {
				t.Fatalf("constructor changed node or removed candidates: %v", spy.deletes)
			}
		})
	}
}

func TestBreakerPopLazyTransitions(t *testing.T) {
	empty := errors.New("no provide items")
	future := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name      string
		seed      *Node
		keys      []uint
		popErr    error
		wantKey   uint
		wantState State
		deleted   []uint
	}{
		{"closed 直接放行并惰性初始化节点", nil, []uint{7}, nil, 7, StateClosed, nil},
		{"open 未过期移出本请求", &Node{state: StateOpen, expiry: future}, []uint{1, 2}, nil, 2, StateOpen, []uint{1}},
		{"open 候选耗尽透传错误", &Node{state: StateOpen, expiry: future}, []uint{1}, empty, 0, StateOpen, []uint{1}},
		{"open 过期允许探测", &Node{state: StateOpen, expiry: time.Now().Add(-time.Hour), failCount: 2}, []uint{1}, nil, 1, StateHalfOpen, nil},
		{"halfopen 直接放行", &Node{state: StateHalfOpen}, []uint{1}, nil, 1, StateHalfOpen, nil},
		{"重复 open 候选终止循环", &Node{state: StateOpen, expiry: future}, []uint{1, 1}, nil, 0, StateOpen, []uint{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupBreaker(t, 200*time.Millisecond)
			if tc.seed != nil {
				nodes[1] = tc.seed
			}
			spy := &spyBalancer{keys: tc.keys, popErr: tc.popErr}
			key, err := BalancerWrapperBreaker(spy).Pop()
			if key != tc.wantKey || (err != nil) != (tc.wantKey == 0) {
				t.Fatalf("Pop = %d, %v; want key %d", key, err, tc.wantKey)
			}
			if tc.popErr != nil && !errors.Is(err, tc.popErr) {
				t.Fatalf("Pop error = %v, want %v", err, tc.popErr)
			}
			if !slices.Equal(spy.deletes, tc.deleted) {
				t.Fatalf("Delete calls = %v, want %v", spy.deletes, tc.deleted)
			}
			checkNode(t, tc.keys[0], tc.wantState, 0, 0)
		})
	}
}

func TestBreakerPopInitializesNode(t *testing.T) {
	setupBreaker(t, 50*time.Millisecond)
	b := BalancerWrapperBreaker(&spyBalancer{keys: []uint{42}})
	b.RecordFailure(42)
	b.Success(42)
	if getNode(42) != nil {
		t.Fatal("feedback initialized an unseen node")
	}
	if key, err := b.Pop(); key != 42 || err != nil {
		t.Fatalf("Pop = %d, %v; want 42, nil", key, err)
	}
	checkNode(t, 42, StateClosed, 0, 0)
}

func closedBreaker(t *testing.T, window time.Duration) (*Breaker, *spyBalancer) {
	t.Helper()
	setupBreaker(t, window)
	spy := &spyBalancer{keys: []uint{7}}
	b := BalancerWrapperBreaker(spy)
	if key, err := b.Pop(); key != 7 || err != nil {
		t.Fatalf("Pop = %d, %v; want 7, nil", key, err)
	}
	return b, spy
}

func TestBreakerTripsToOpen(t *testing.T) {
	for _, tc := range []struct {
		name             string
		fail             func(*Breaker, uint)
		deletes, reduces []uint
	}{
		{"delete", (*Breaker).Delete, []uint{7, 7, 7}, nil},
		{"reduce", (*Breaker).Reduce, nil, []uint{7, 7, 7}},
		{"terminal failure", (*Breaker).RecordFailure, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, spy := closedBreaker(t, 80*time.Millisecond)
			tc.fail(b, 7)
			tc.fail(b, 7)
			checkNode(t, 7, StateClosed, 2, 0)
			before := time.Now()
			tc.fail(b, 7)
			expiry := checkNode(t, 7, StateOpen, 0, 0)
			if expiry.Before(before.Add(SleepWindow)) {
				t.Fatalf("premature expiry: %v", expiry)
			}
			if !slices.Equal(spy.deletes, tc.deletes) || !slices.Equal(spy.reduces, tc.reduces) {
				t.Fatalf("Delete=%v Reduce=%v", spy.deletes, spy.reduces)
			}
			b.RecordFailure(7)
			b.Success(7)
			if checkNode(t, 7, StateOpen, 1, 0) != expiry {
				t.Fatal("late feedback extended cooldown")
			}
		})
	}
}

func TestBreakerSuccessResetsClosedFailCount(t *testing.T) {
	b, _ := closedBreaker(t, 200*time.Millisecond)
	for range 2 {
		b.Delete(7)
		b.Delete(7)
		checkNode(t, 7, StateClosed, 2, 0)
		b.Success(7)
		checkNode(t, 7, StateClosed, 0, 0)
	}
}

func TestBreakerHalfOpenTransitions(t *testing.T) {
	t.Run("halfopen 失败立刻回 open", func(t *testing.T) {
		setupBreaker(t, 200*time.Millisecond)
		nodes[7] = &Node{state: StateHalfOpen}
		spy := &spyBalancer{}
		before := time.Now()
		BalancerWrapperBreaker(spy).Delete(7)
		if expiry := checkNode(t, 7, StateOpen, 0, 0); expiry.Before(before.Add(SleepWindow)) {
			t.Fatalf("premature expiry: %v", expiry)
		}
		if !slices.Equal(spy.deletes, []uint{7}) {
			t.Fatalf("Delete calls = %v, want [7]", spy.deletes)
		}
	})
	t.Run("halfopen 成功达标关闭", func(t *testing.T) {
		setupBreaker(t, 200*time.Millisecond)
		nodes[7] = &Node{state: StateHalfOpen}
		spy := &spyBalancer{}
		b := BalancerWrapperBreaker(spy)
		Skip(b, 7)
		checkNode(t, 7, StateHalfOpen, 0, 0)
		b.Success(7)
		checkNode(t, 7, StateHalfOpen, 0, 1)
		b.Success(7)
		checkNode(t, 7, StateClosed, 0, 0)
		if !slices.Equal(spy.successes, []uint{7, 7}) || !slices.Equal(spy.deletes, []uint{7}) {
			t.Fatalf("Success=%v Delete=%v", spy.successes, spy.deletes)
		}
	})
}

func TestBreakerConcurrentMixedAccess(t *testing.T) {
	setupBreaker(t, 20*time.Millisecond)
	var wg sync.WaitGroup
	for key := uint(1); key <= 8; key++ {
		for range 4 {
			wg.Go(func() {
				for j := range 50 {
					b := BalancerWrapperBreaker(NewLottery(map[uint]int{key: 1}))
					k, err := b.Pop()
					if err != nil {
						continue
					}
					switch j % 3 {
					case 0:
						b.Success(k)
					case 1:
						b.Reduce(k)
					default:
						b.Delete(k)
					}
				}
			})
		}
	}
	wg.Wait()
}

// 每个请求持有自己的候选池，而熔断节点状态全局共享。
func BenchmarkBreakerPopSuccess(b *testing.B) {
	setupBreaker(b, SleepWindow)
	for k := uint(1); k <= 8; k++ {
		initNode(k)
	}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			breaker := BalancerWrapperBreaker(NewLottery(map[uint]int{1: 1, 2: 1, 3: 1, 4: 1, 5: 1, 6: 1, 7: 1, 8: 1}))
			key, err := breaker.Pop()
			if err != nil {
				b.Fatalf("Pop() unexpected error: %v", err)
			}
			breaker.Success(key)
		}
	})
}
