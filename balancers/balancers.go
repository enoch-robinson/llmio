package balancers

import (
	"cmp"
	"container/list"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"

	"github.com/samber/lo"
)

type Balancer interface {
	Pop() (uint, error)
	Delete(key uint)
	Reduce(key uint)
	Success(key uint)
	// Empty 报告候选池是否已无可用项。调用方用它判断何时降级到备用池，
	// 语义是「池里没有任何可能被 Pop 出来的候选」，而非「全部候选都成功过」。
	Empty() bool
}

// 按权重概率抽取，类似抽签。
type Lottery struct {
	store map[uint]int
}

func disabled(_ uint, weight int) bool {
	return weight <= 0
}

func NewLottery(items map[uint]int) *Lottery {
	maps.DeleteFunc(items, disabled)
	return &Lottery{store: items}
}

func (w *Lottery) Pop() (uint, error) {
	if len(w.store) == 0 {
		return 0, fmt.Errorf("no provide items or all items are disabled")
	}
	total := 0
	for _, v := range w.store {
		total += v
	}
	if total <= 0 {
		return 0, fmt.Errorf("total provide weight must be greater than 0")
	}
	r := rand.IntN(total)
	for k, v := range w.store {
		if r < v {
			return k, nil
		}
		r -= v
	}
	return 0, fmt.Errorf("unexpected error")
}

func (w *Lottery) Delete(key uint) {
	delete(w.store, key)
}

func (w *Lottery) Reduce(key uint) {
	if weight, ok := w.store[key]; ok {
		w.store[key] = weight - weight/3
	}
}

func (*Lottery) Success(uint) {}

func (w *Lottery) Empty() bool {
	return len(w.store) == 0
}

// Rotor 按权重降序取队首，只有降权才移动到队尾。
type Rotor struct {
	*list.List
}

func NewRotor(items map[uint]int) *Rotor {
	l := list.New()
	entries := lo.Entries(items)
	slices.SortFunc(entries, func(a lo.Entry[uint, int], b lo.Entry[uint, int]) int {
		return cmp.Compare(b.Value, a.Value)
	})
	for _, entry := range entries {
		if !disabled(entry.Key, entry.Value) {
			l.PushBack(entry.Key)
		}
	}
	return &Rotor{List: l}
}

func (w *Rotor) Pop() (uint, error) {
	if e := w.Front(); e != nil {
		return e.Value.(uint), nil
	}
	return 0, fmt.Errorf("no provide items")
}

func (w *Rotor) find(key uint) *list.Element {
	for e := w.Front(); e != nil; e = e.Next() {
		if e.Value.(uint) == key {
			return e
		}
	}
	return nil
}

func (w *Rotor) Delete(key uint) {
	if e := w.find(key); e != nil {
		w.Remove(e)
	}
}

func (w *Rotor) Reduce(key uint) {
	if e := w.find(key); e != nil {
		w.MoveToBack(e)
	}
}

func (*Rotor) Success(uint) {}

func (w *Rotor) Empty() bool {
	return w.Len() == 0
}
