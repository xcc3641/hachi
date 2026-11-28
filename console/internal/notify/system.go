package notify

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
)

// System shows notifications through mygo: the Notice's ID is the
// notification's, so App.OnNotificationClick gets the deep link to open,
// a click on one of an earlier run included (desktop.go registers it).
// macOS shows notifications of packaged apps only; elsewhere it does
// nothing.
type System struct{}

func (System) Send(ctx context.Context, n Notice) error {
	if !mygo.NotificationsSupported() {
		return nil
	}
	err := mygo.NewNotification(mygo.NotificationOptions{
		ID:       n.ID,
		Title:    n.Title,
		Subtitle: n.Subtitle,
		Body:     n.Body,
		Group:    n.Group,
	}).ShowContext(ctx)
	if errors.Is(err, mygo.ErrNotificationsDenied) {
		return ErrDenied
	}
	return err
}
