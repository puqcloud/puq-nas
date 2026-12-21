// SPDX-License-Identifier: GPL-3.0-or-later

package events

import (
	"testing"
	"time"
)

func TestHubPublishAndUnsubscribe(t *testing.T) {
	hub := NewHub()
	ch1, unsub1 := hub.Subscribe()
	ch2, unsub2 := hub.Subscribe()
	defer unsub2()

	hub.Publish("storage.changed", map[string]string{"reason": "pool_created"})

	for idx, ch := range []<-chan Event{ch1, ch2} {
		select {
		case evt := <-ch:
			if evt.Type != "storage.changed" {
				t.Fatalf("subscriber %d got unexpected type: %s", idx, evt.Type)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d did not receive event in time", idx)
		}
	}

	unsub1()
	hub.Publish("notifications.updated", nil)

	select {
	case evt := <-ch2:
		if evt.Type != "notifications.updated" {
			t.Fatalf("expected notifications.updated, got %s", evt.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("ch2 did not receive second event")
	}
}
