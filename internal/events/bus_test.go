package events

import (
	"sync"
	"testing"
)

func TestPublishFanout(t *testing.T) {
	b := New()
	a, closeA := b.Subscribe()
	c, closeC := b.Subscribe()
	defer closeA()
	defer closeC()

	b.Publish(Event{Type: TaskUpdated, TaskID: "tsk_1"})
	for _, ch := range []<-chan Event{a, c} {
		select {
		case ev := <-ch:
			if ev.TaskID != "tsk_1" || ev.Type != TaskUpdated {
				t.Fatalf("unexpected event %+v", ev)
			}
		default:
			t.Fatal("subscriber did not receive the event")
		}
	}
}

func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	b := New()
	_, closeSub := b.Subscribe()
	defer closeSub()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 500; i++ {
			b.Publish(Event{Type: MessageAppended, Seq: int64(i)})
		}
		close(done)
	}()
	<-done
	if b.Dropped() == 0 {
		t.Log("no drops (buffer was large enough); behaviour is still non-blocking")
	}
}

func TestUnsubscribeClosesChannel(t *testing.T) {
	b := New()
	ch, closeSub := b.Subscribe()
	closeSub()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed")
	}
	if b.Subscribers() != 0 {
		t.Fatalf("subscribers = %d", b.Subscribers())
	}
}

func TestConcurrentSubscribePublish(t *testing.T) {
	b := New()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch, closeSub := b.Subscribe()
			defer closeSub()
			b.Publish(Event{Type: TaskUpdated})
			select {
			case <-ch:
			default:
			}
		}()
	}
	wg.Wait()
	if b.Subscribers() != 0 {
		t.Fatalf("leaked subscribers: %d", b.Subscribers())
	}
}
