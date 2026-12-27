package balancers

import (
	"testing"
)

func TestBalancerEligibleWeights(t *testing.T) {
	for _, tc := range []struct {
		name        string
		newBalancer func(map[uint]int) Balancer
	}{
		{"lottery", func(items map[uint]int) Balancer { return NewLottery(items) }},
		{"rotor", func(items map[uint]int) Balancer { return NewRotor(items) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, items := range []map[uint]int{nil, {1: 0, 2: 0}, {1: -1, 2: 0}} {
				b := tc.newBalancer(items)
				if _, err := b.Pop(); err == nil || !b.Empty() {
					t.Fatalf("expected empty pool for %v", items)
				}
			}
			valid := tc.newBalancer(map[uint]int{1: 10, 2: 3})
			valid.Reduce(1)
			valid.Delete(2)
			if id, err := valid.Pop(); err != nil || id != 1 || valid.Empty() {
				t.Fatalf("429 must retain candidate: id=%d err=%v", id, err)
			}
			valid.Delete(1)
			if _, err := valid.Pop(); err == nil || !valid.Empty() {
				t.Fatal("last deletion must exhaust pool")
			}
			b := tc.newBalancer(map[uint]int{1: 0, 2: -10, 3: 1})
			for range 2 {
				if id, err := b.Pop(); err != nil || id != 3 {
					t.Errorf("only positive weight should be selected: id=%d err=%v", id, err)
				}
				b.Reduce(3)
			}
			b.Delete(3)
			b.Reduce(3)
			if _, err := b.Pop(); err == nil || !b.Empty() {
				t.Errorf("non-positive or removed items kept pool alive: err=%v", err)
			}
		})
	}
}

func TestLotteryPopSingle(t *testing.T) {
	w := NewLottery(map[uint]int{5: 3})
	for range 5 {
		id, err := w.Pop()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != 5 {
			t.Fatalf("expected id 5, got %d", id)
		}
	}
}

func TestRotor(t *testing.T) {
	for _, tc := range []struct {
		name           string
		items          map[uint]int
		reduce, remove uint
		want           []uint
	}{
		{"initial order", map[uint]int{1: 5, 2: 15, 3: 10, 4: 20, 5: 8}, 0, 0, []uint{4, 2, 3, 5, 1}},
		{"delete middle", map[uint]int{1: 10, 2: 20, 3: 30}, 0, 2, []uint{3, 1}},
		{"reduce front", map[uint]int{1: 10, 2: 20, 3: 30}, 3, 0, []uint{2, 1, 3}},
		{"missing items", map[uint]int{1: 10, 2: 20}, 999, 999, []uint{2, 1}},
		{"reduce then delete", map[uint]int{1: 10, 2: 20, 3: 30, 4: 40}, 3, 1, []uint{4, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewRotor(tc.items)
			if tc.reduce != 0 {
				b.Reduce(tc.reduce)
			}
			if tc.remove != 0 {
				b.Delete(tc.remove)
			}
			if b.Len() != len(tc.want) {
				t.Fatalf("length=%d want=%d", b.Len(), len(tc.want))
			}
			for _, want := range tc.want {
				for range 2 {
					id, err := b.Pop()
					if err != nil || id != want {
						t.Fatalf("Pop=%d err=%v want=%d", id, err, want)
					}
					b.Success(id)
				}
				b.Delete(want)
			}
			if !b.Empty() {
				t.Fatal("queue not exhausted")
			}
		})
	}
}

func BenchmarkLottery(b *testing.B) {
	items := map[uint]int{
		1: 10,
		2: 20,
		3: 30,
		4: 40,
		5: 50,
	}

	b.Run("Pop", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			w := NewLottery(items)
			w.Pop()
		}
	})

	b.Run("Delete", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			w := NewLottery(items)
			w.Delete(3)
		}
	})

	b.Run("Reduce", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			w := NewLottery(items)
			w.Reduce(3)
		}
	})
}

func BenchmarkRotor(b *testing.B) {
	items := map[uint]int{
		1: 10,
		2: 20,
		3: 30,
		4: 40,
		5: 50,
	}

	b.Run("Pop", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			wl := NewRotor(items)
			wl.Pop()
		}
	})

	b.Run("Delete", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			wl := NewRotor(items)
			wl.Delete(3)
		}
	})

	b.Run("Reduce", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			wl := NewRotor(items)
			wl.Reduce(3)
		}
	})
}
