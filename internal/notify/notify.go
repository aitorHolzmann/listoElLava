package notify

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
)

const NoPhoneFallbackNotice = "Notificado en la app (sin teléfono registrado)"

type EventNotification struct {
	UserID     int64
	TurnID     *int64
	Kind       string
	Message    string
	OccurredAt time.Time
}

type Notifier interface {
	Notify(ctx context.Context, ev EventNotification) error
}

type WhatsAppPrompt struct {
	URL                  string
	RecipientPublicLabel string
	Message              string
	HasPhone             bool
	FallbackNotice       string
}

type InAppNotifier struct {
	queries *db.Queries
	clock   func() time.Time
}

func NewInAppNotifier(store *db.Store, clock func() time.Time) *InAppNotifier {
	if clock == nil {
		clock = time.Now
	}
	var q *db.Queries
	if store != nil {
		q = store.Queries()
	}
	return &InAppNotifier{
		queries: q,
		clock:   clock,
	}
}

func (n *InAppNotifier) WithQueries(q *db.Queries) *InAppNotifier {
	if n == nil {
		return &InAppNotifier{
			queries: q,
			clock:   time.Now,
		}
	}
	return &InAppNotifier{
		queries: q,
		clock:   n.clock,
	}
}

func (n *InAppNotifier) Notify(ctx context.Context, ev EventNotification) error {
	if n == nil || n.queries == nil {
		return fmt.Errorf("in-app notifier missing queries")
	}
	occurredAt := ev.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = n.clock()
	}
	if _, err := n.queries.CreateNotification(ctx, db.CreateNotificationParams{
		UserID:    ev.UserID,
		TurnID:    ev.TurnID,
		Kind:      ev.Kind,
		Message:   ev.Message,
		CreatedAt: occurredAt.UTC(),
	}); err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	return nil
}

func BuildWhatsAppURL(normalizedPhone, message string) string {
	phone := strings.TrimSpace(normalizedPhone)
	if phone == "" {
		return ""
	}
	if message == "" {
		return "https://wa.me/" + phone
	}
	return "https://wa.me/" + phone + "?text=" + url.QueryEscape(message)
}

func BuildWhatsAppPrompt(recipientLabel, normalizedPhone, message string) WhatsAppPrompt {
	waURL := BuildWhatsAppURL(normalizedPhone, message)
	if waURL == "" {
		return WhatsAppPrompt{
			RecipientPublicLabel: recipientLabel,
			Message:              message,
			HasPhone:             false,
			FallbackNotice:       NoPhoneFallbackNotice,
		}
	}
	return WhatsAppPrompt{
		URL:                  waURL,
		RecipientPublicLabel: recipientLabel,
		Message:              message,
		HasPhone:             true,
	}
}

func ReleaseMessage(machineName, moduleName string) string {
	return fmt.Sprintf("Ya liberé el %s (%s), es tu turno.", machineName, moduleName)
}

func CancelMessage(machineName, moduleName string) string {
	return fmt.Sprintf("Cancelé mi turno en %s (%s), se adelantó tu turno.", machineName, moduleName)
}

func OvertimeNudgeMessage(machineName, moduleName string, overtimeMinutes int) string {
	if overtimeMinutes < 0 {
		overtimeMinutes = 0
	}
	return fmt.Sprintf("Terminó tu ciclo en %s (%s) hace %d min, ¿podés retirar la ropa?", machineName, moduleName, overtimeMinutes)
}

func SwapRequestedMessage(moduleName string) string {
	return fmt.Sprintf("Te pedí intercambiar turno en Lavarropas (%s). Revisalo en la web.", moduleName)
}

func SwapAcceptedMessage(moduleName string) string {
	return fmt.Sprintf("Acepté el intercambio de turno en Lavarropas (%s).", moduleName)
}

func SwapRejectedMessage(moduleName string) string {
	return fmt.Sprintf("Rechacé el intercambio de turno en Lavarropas (%s).", moduleName)
}
