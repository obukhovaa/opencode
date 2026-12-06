package permission

import (
	"context"
	"testing"
)

type testWaitObserver struct{ starts, ends int }

func (o *testWaitObserver) WaitStarted() { o.starts++ }
func (o *testWaitObserver) WaitEnded()   { o.ends++ }

func TestWithWaitObserverChainsEveryLevel(t *testing.T) {
	first, second, third := &testWaitObserver{}, &testWaitObserver{}, &testWaitObserver{}
	ctx := WithWaitObserver(WithWaitObserver(WithWaitObserver(context.Background(), first), second), third)
	ctx = WithWaitObserver(ctx, nil)
	observer := ctx.Value(waitObserverKeyType{}).(WaitObserver)
	observer.WaitStarted()
	observer.WaitStarted()
	observer.WaitEnded()
	observer.WaitEnded()
	for _, got := range []*testWaitObserver{first, second, third} {
		if got.starts != 2 || got.ends != 2 {
			t.Fatalf("observer lost nested wait: %+v", got)
		}
	}
}

func TestWaitGroupPausesOnlyWhenAllOutstandingMembersWait(t *testing.T) {
	parent := &testWaitObserver{}
	ctx, done := WithWaitGroup(WithWaitObserver(context.Background(), parent), 3)
	observer := ctx.Value(waitObserverKeyType{}).(WaitObserver)
	observer.WaitStarted()
	observer.WaitStarted()
	if parent.starts != 0 {
		t.Fatal("a member is still active")
	}
	done()
	if parent.starts != 1 {
		t.Fatal("all outstanding members are waiting")
	}
	observer.WaitEnded()
	if parent.ends != 1 {
		t.Fatal("work resumed")
	}
	done()
	if parent.starts != 2 {
		t.Fatal("last member is waiting")
	}
	observer.WaitEnded()
	done()
	if parent.ends != 2 {
		t.Fatal("group left parent suspended")
	}
}
