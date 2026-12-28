package herdr

import (
	"context"
	"fmt"
)

// Notification sounds accepted by notification.show.
const (
	NotificationSoundNone    = "none"
	NotificationSoundDone    = "done"
	NotificationSoundRequest = "request"
)

// NotificationShow asks herdr to raise a desktop notification. It is a
// best-effort user-facing courtesy: callers should treat an error as a debug
// detail, never as a reason to change task state.
func (c *Client) NotificationShow(ctx context.Context, title, body, sound string) error {
	switch sound {
	case "", NotificationSoundNone, NotificationSoundDone, NotificationSoundRequest:
	default:
		return fmt.Errorf("herdr: notification.show: unknown sound %q", sound)
	}
	if title == "" {
		return fmt.Errorf("herdr: notification.show: title is required")
	}
	params := struct {
		Title string `json:"title"`
		Body  string `json:"body,omitempty"`
		Sound string `json:"sound,omitempty"`
	}{Title: title, Body: body, Sound: sound}
	return c.call(ctx, "notification.show", params, nil)
}
