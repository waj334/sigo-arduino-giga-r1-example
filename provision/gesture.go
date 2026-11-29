package provision

import "time"

type Action uint8

const (
	NoAction Action = iota
	Program
	Lock
	Inspect
	HTTPS
	LockCanceled
)

const LockHold = 5 * time.Second

// Gesture triggers only on release inside the original button. Leaving the
// button cancels the gesture, so dragging onto LOCK cannot arm it.
type Gesture struct {
	pressed Action
	since   time.Time
	down    bool
	blocked bool
}

func ButtonAt(x, y, width int) Action {
	if y < 72 || y >= 120 || x < 16 || x >= width-16 {
		return NoAction
	}
	w := (width - 56) / 4
	for i := 0; i < 4; i++ {
		left := 16 + i*(w+8)
		if x >= left && x < left+w {
			return Action(int(Program) + i)
		}
	}
	return NoAction
}

func (g *Gesture) Cancel() { *g = Gesture{} }

// Block ignores the current contact until every finger has been released.
// Use this while busy or after multiple fingers so a disabled press cannot
// later become a live lock gesture.
func (g *Gesture) Block() { *g = Gesture{blocked: true} }

func (g *Gesture) Update(x, y, width int, down bool, now time.Time) Action {
	if g.blocked {
		if !down {
			g.Cancel()
		}
		return NoAction
	}
	hit := ButtonAt(x, y, width)
	if down {
		if !g.down {
			g.pressed, g.since, g.down = hit, now, true
		}
		if hit != g.pressed {
			g.pressed = NoAction
		}
		return NoAction
	}
	if !g.down {
		return NoAction
	}
	action, since := g.pressed, g.since
	g.Cancel()
	if hit != action {
		return NoAction
	}
	if action == Lock && now.Sub(since) < LockHold {
		return LockCanceled
	}
	return action
}

func (g *Gesture) Held(now time.Time) time.Duration {
	if !g.down || g.pressed != Lock {
		return 0
	}
	return now.Sub(g.since)
}
