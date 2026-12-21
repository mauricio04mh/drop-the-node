package placement

import (
	"slices"
	"testing"

	"github.com/mauricio04mh/drop-the-node/native/internal/testvectors"
)

func TestOrderMatchesThePrototype(t *testing.T) {
	v := testvectors.Load(t)
	for _, c := range v.Orders {
		if got := Order(c.ID, v.Stores); !slices.Equal(got, c.Order) {
			t.Errorf("Order(%s) = %v, want %v", c.ID, got, c.Order)
		}
	}
}

func TestOrderDoesNotDependOnInputOrder(t *testing.T) {
	v := testvectors.Load(t)
	reversed := slices.Clone(v.Stores)
	slices.Reverse(reversed)
	for _, c := range v.Orders {
		if !slices.Equal(Order(c.ID, reversed), c.Order) {
			t.Fatalf("order of %s depends on the input order", c.ID)
		}
	}
}

func TestRemovingAStoreKeepsTheOthersInOrder(t *testing.T) {
	v := testvectors.Load(t)
	for _, c := range v.Orders {
		without := slices.DeleteFunc(slices.Clone(v.Stores), func(s string) bool { return s == "store-3" })
		want := slices.DeleteFunc(slices.Clone(c.Order), func(s string) bool { return s == "store-3" })
		if got := Order(c.ID, without); !slices.Equal(got, want) {
			t.Fatalf("removing store-3 reordered %s: %v, want %v", c.ID, got, want)
		}
	}
}
