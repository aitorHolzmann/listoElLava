package service

import (
	"context"
	"fmt"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
)

type NotificationItem struct {
	ID        int64
	UserID    int64
	TurnID    *int64
	Kind      string
	Message   string
	ReadAt    *time.Time
	CreatedAt time.Time
}

type NotificationInbox struct {
	Items       []NotificationItem
	UnreadCount int64
}

type NotificationService struct {
	store *db.Store
	clock func() time.Time
}

func NewNotificationService(store *db.Store, clock func() time.Time) *NotificationService {
	if clock == nil {
		clock = time.Now
	}
	return &NotificationService{
		store: store,
		clock: clock,
	}
}

func (s *NotificationService) ListForUser(ctx context.Context, userID int64, limit int32) (NotificationInbox, error) {
	if userID <= 0 {
		return NotificationInbox{}, domain.ErrForbidden
	}
	if limit <= 0 {
		limit = 50
	}

	rows, err := s.store.Queries().ListNotificationsByUser(ctx, db.ListNotificationsByUserParams{
		UserID: userID,
		Limit:  limit,
	})
	if err != nil {
		return NotificationInbox{}, fmt.Errorf("list notifications: %w", err)
	}

	unread, err := s.store.Queries().CountUnreadNotifications(ctx, userID)
	if err != nil {
		return NotificationInbox{}, fmt.Errorf("count unread notifications: %w", err)
	}

	items := make([]NotificationItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, NotificationItem{
			ID:        r.ID,
			UserID:    r.UserID,
			TurnID:    r.TurnID,
			Kind:      r.Kind,
			Message:   r.Message,
			ReadAt:    r.ReadAt,
			CreatedAt: r.CreatedAt,
		})
	}

	return NotificationInbox{
		Items:       items,
		UnreadCount: unread,
	}, nil
}

func (s *NotificationService) MarkRead(ctx context.Context, userID, notificationID int64) error {
	if userID <= 0 {
		return domain.ErrForbidden
	}
	if notificationID <= 0 {
		return domain.ErrNotFound
	}

	nowUTC := s.clock().UTC()
	rows, err := s.store.Queries().MarkNotificationRead(ctx, db.MarkNotificationReadParams{
		ID:     notificationID,
		UserID: userID,
		ReadAt: &nowUTC,
	})
	if err != nil {
		return fmt.Errorf("mark notification read: %w", err)
	}
	if rows == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func sendNotificationInTx(
	ctx context.Context,
	notifier notify.Notifier,
	q *db.Queries,
	ev notify.EventNotification,
) error {
	if notifier == nil {
		return notify.NewInAppNotifier(nil, nil).WithQueries(q).Notify(ctx, ev)
	}
	if inApp, ok := notifier.(*notify.InAppNotifier); ok {
		return inApp.WithQueries(q).Notify(ctx, ev)
	}
	return notifier.Notify(ctx, ev)
}
