package events

import (
	"testing"
)

type recNotifier struct {
	kinds []string
	to    []Audience
}

func (r *recNotifier) NotifyHook(kind string, to Audience, f Failure) {
	r.kinds = append(r.kinds, kind)
	r.to = append(r.to, to)
}

func TestHooksAudienceAndNotifier(t *testing.T) {
	b := NewBroker()
	owner := b.Subscribe("owner", false)
	shared := b.Subscribe("bob", false)
	other := b.Subscribe("eve", false)
	admin := b.Subscribe("root", true)
	n := &recNotifier{}
	b.SetNotifier(n)

	b.MoveFinished(Audience{OwnerID: "owner", Users: []string{"bob"}}, Failure{DeviceID: "d", ID: "m"})
	for name, s := range map[string]*Subscriber{"owner": owner, "shared": shared, "admin": admin} {
		select {
		case ev := <-s.C:
			if ev.Type != KindMoveFinished {
				t.Fatalf("%s: %s", name, ev.Type)
			}
		default:
			t.Fatalf("%s got no event", name)
		}
	}
	select {
	case ev := <-other.C:
		t.Fatalf("unrelated user got %s", ev.Type)
	default:
	}
	if len(n.kinds) != 1 || n.kinds[0] != KindMoveFinished || n.to[0].Users[0] != "bob" {
		t.Fatalf("notifier: %v %v", n.kinds, n.to)
	}
}
