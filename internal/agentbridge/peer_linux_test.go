package agentbridge

import (
	"errors"
	"testing"
)

func TestPeerDescent(t *testing.T) {
	parents := map[int]int{100: 10, 10: 1, 300: 200, 200: 50, 50: 1, 400: 0}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, errors.New("gone")
	}
	for pid, ok := range map[int]bool{
		100: true,  // another process
		50:  true,  // the bridge itself
		200: false, // app-server
		300: false, // a command of the agent
		400: true,  // the top of another namespace
		999: false, // ended meanwhile
		0:   false, // in a namespace that cannot be seen
	} {
		if err := notOurs(pid, 50, parent); (err == nil) != ok {
			t.Errorf("pid %d: %v", pid, err)
		}
	}
}
