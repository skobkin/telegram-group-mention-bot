package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"telegram-group-mention-bot/internal/storage"

	"github.com/getsentry/sentry-go"
	t "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

type countingTransport struct {
	mu     sync.Mutex
	events int
}

func (c *countingTransport) Configure(sentry.ClientOptions) {}
func (c *countingTransport) SendEvent(*sentry.Event)        { c.mu.Lock(); c.events++; c.mu.Unlock() }
func (c *countingTransport) Flush(time.Duration) bool       { return true }
func (c *countingTransport) FlushWithContext(context.Context) bool {
	return true
}
func (c *countingTransport) Close() {}

func (c *countingTransport) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.events
}

// bindSentry points the global hub at a counting transport for the duration of the test.
func bindSentry(tb *testing.T) *countingTransport {
	tb.Helper()

	transport := &countingTransport{}

	client, err := sentry.NewClient(sentry.ClientOptions{Dsn: "https://k@s.example.com/1", Transport: transport})
	if err != nil {
		tb.Fatal(err)
	}

	hub := sentry.CurrentHub()
	previous := hub.Client()
	hub.BindClient(client)
	tb.Cleanup(func() { hub.BindClient(previous) })

	return transport
}

func TestPanicIsReportedOnce(tb *testing.T) {
	transport := bindSentry(tb)

	if err := recoverFromPanic("boom"); err != nil {
		tb.Fatalf("recovery must let the update loop continue, got %v", err)
	}

	if transport.count() != 1 {
		tb.Fatalf("expected one event for the panic, got %d", transport.count())
	}
}

func TestOnlyUnexpectedErrorsAreReported(tb *testing.T) {
	transport := bindSentry(tb)

	for _, err := range []error{
		storage.ErrNotFound,
		fmt.Errorf("find: %w", storage.ErrAlreadyExists),
		storage.ErrEmptyGroupName,
		context.Canceled,
		fmt.Errorf("send: %w", context.DeadlineExceeded),
		&ta.Error{ErrorCode: 403, Description: "Forbidden: bot was kicked"},
		&ta.Error{ErrorCode: 429, Description: "Too Many Requests"},
	} {
		logError("bot: test", err)
	}

	if transport.count() != 0 {
		tb.Fatalf("expected errors must not be reported, got %d events", transport.count())
	}

	logError("bot: test", errors.New("database exploded"))

	if transport.count() != 1 {
		tb.Fatalf("an unexpected error is reported exactly once, got %d", transport.count())
	}
}

func TestNoReportingWithoutClient(tb *testing.T) {
	hub := sentry.CurrentHub()
	previous := hub.Client()
	hub.BindClient(nil)
	tb.Cleanup(func() { hub.BindClient(previous) })

	// must be a harmless no-op
	logError("bot: test", errors.New("x"))

	_ = recoverFromPanic("boom")
}

// flakyStore fails the lookups and writes a handler can hit after the up-front checks, like a
// database that went away mid-request.
type flakyStore struct {
	Store

	fail bool
}

var errBoom = errors.New("disk I/O error")

func (f *flakyStore) GetGroupByID(ctx context.Context, id uint) (*storage.MentionGroup, error) {
	if f.fail {
		return nil, errBoom
	}

	return f.Store.GetGroupByID(ctx, id)
}

func (f *flakyStore) RenameGroup(ctx context.Context, chatID int64, oldName, newName string) error {
	if f.fail {
		return errBoom
	}

	return f.Store.RenameGroup(ctx, chatID, oldName, newName)
}

func (f *flakyStore) AddAlias(ctx context.Context, chatID int64, groupName, alias string) error {
	if f.fail {
		return errBoom
	}

	return f.Store.AddAlias(ctx, chatID, groupName, alias)
}

func (f *flakyStore) RemoveAlias(ctx context.Context, chatID int64, alias string) (bool, error) {
	if f.fail {
		return false, errBoom
	}

	return f.Store.RemoveAlias(ctx, chatID, alias)
}

func (f *flakyStore) GetGroupsByChat(ctx context.Context, chatID int64) ([]storage.MentionGroup, error) {
	if f.fail {
		return nil, errBoom
	}

	return f.Store.GetGroupsByChat(ctx, chatID)
}

// Storage logs its failures but never reports them, so every handler path that swallows a storage
// error must go through logError or the failure never reaches Sentry.
func TestStorageFailuresInHandlersAreReported(tb *testing.T) {
	h := newHarness(tb)
	admin := h.user(1, "admin", "Admin")
	h.api.statuses = map[int64]string{1: t.MemberStatusAdministrator}
	h.group("devs", 1)

	ask := h.run(admin, "/del devs force")
	confirm := ask.ReplyMarkup.(*t.InlineKeyboardMarkup).InlineKeyboard[0][0].CallbackData
	devs := h.devsID()

	flaky := &flakyStore{Store: h.bot.storage}
	h.bot.storage = flaky
	flaky.fail = true

	transport := bindSentry(tb)

	steps := map[string]func(){
		"rename":          func() { h.run2(admin, "/rename devs dev") },
		"alias":           func() { h.run2(admin, "/alias devs d") },
		"unalias":         func() { h.run2(admin, "/unalias d") },
		"callback lookup": func() { h.press(admin, callbackData{action: "join", groupID: devs}.String(), nil) },
		"picker page": func() {
			h.press(admin, callbackData{paging: true, action: "show", page: 1, requester: admin.ID}.String(), nil)
		},
		"force-delete lookup": func() { h.press(admin, confirm, nil) },
	}

	for name, step := range steps {
		before := transport.count()

		step()

		if transport.count() != before+1 {
			tb.Errorf("%s: expected exactly one Sentry event, got %d", name, transport.count()-before)
		}
	}
}
