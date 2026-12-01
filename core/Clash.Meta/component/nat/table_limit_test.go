package nat

import (
	"testing"

	C "github.com/metacubex/mihomo/constant"
)

type testSender struct{ C.PacketSender }

func TestLimitedTableAdmissionAndReuse(t *testing.T) {
	table := NewLimited(2)
	maker := func() C.PacketSender { return &testSender{} }
	first, loaded := table.GetOrCreate("a", maker)
	if first == nil || loaded {
		t.Fatal("first admission failed")
	}
	if _, loaded := table.GetOrCreate("b", maker); loaded {
		t.Fatal("new key reported loaded")
	}
	if got, _ := table.GetOrCreate("c", maker); got != nil {
		t.Fatal("full NAT table admitted a new session")
	}
	if got, loaded := table.GetOrCreate("a", maker); got != first || !loaded {
		t.Fatal("existing session was not retained")
	}
	table.Delete("a")
	table.Delete("a")
	if got, loaded := table.GetOrCreate("c", maker); got == nil || loaded {
		t.Fatal("released slot not reusable")
	}
	if got, _ := table.GetOrCreate("d", maker); got != nil {
		t.Fatal("double deletion released extra capacity")
	}
}
