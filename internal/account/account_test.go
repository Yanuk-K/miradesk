package account

import (
	"context"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestWalletsListAndRole(t *testing.T) {
	w := Wallets{Proxy: "0xAAA", Owner: "0xbbb"}
	if l := w.List(); len(l) != 2 || l[0][0] != Proxy || l[1][0] != Owner {
		t.Fatalf("list = %v", l)
	}
	if w.Role("0xaaa") != Proxy || w.Role("0xBBB") != Owner || w.Role("0xccc") != "" {
		t.Fatal("roles are matched case-insensitively")
	}
	if l := (Wallets{Proxy: "0xA", Owner: "0xa"}).List(); len(l) != 1 {
		t.Fatalf("a single wallet is listed once: %v", l)
	}
}

func TestPositionStatus(t *testing.T) {
	cases := []struct {
		in   polymarket.Position
		want string
	}{
		{polymarket.Position{CurPrice: 0.4, CurrentValue: 4}, "open"},
		{polymarket.Position{CurPrice: 1, CurrentValue: 10, Redeemable: true}, "redeemable"},
		{polymarket.Position{CurPrice: 0, CurrentValue: 0, Redeemable: true}, "lost"},
	}
	for _, c := range cases {
		if got := pmPosition(Proxy, c.in).Status; got != c.want {
			t.Fatalf("%+v → %s, want %s", c.in, got, c.want)
		}
	}
}

func TestConcurrentSnapshotsShareOneBuild(t *testing.T) {
	b := &Book{}
	f := &flight{done: make(chan struct{})}
	b.flight = f
	want := &Snapshot{}
	go func() { f.s = want; close(f.done) }()
	got, err := b.Snapshot(context.Background(), false)
	if err != nil || got != want {
		t.Fatalf("a waiter gets the in-flight build: %v %v", got, err)
	}
}
