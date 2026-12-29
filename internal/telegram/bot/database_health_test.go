package bot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

type healthStore struct {
	adminStoreStub
	upsertErr, policyErr error
}

func (s *healthStore) UpsertChatCatalog(context.Context, adminconfig.ChatCatalogEntry) error {
	return s.upsertErr
}

func (s *healthStore) GetAccessPolicy(context.Context) (adminconfig.AccessPolicy, error) {
	return adminconfig.AccessPolicyAllowlist, s.policyErr
}

func databaseReports(ctx context.Context, t *testing.T, store *healthStore, update tg.Update) []string {
	t.Helper()

	bh, err := th.NewBotHandler(nil, make(chan tg.Update))
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}
	b := &Bot{
		ctx:     context.Background(),
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		cfg:     config.BotConfig{AdminIDs: []int64{7}},
		history: &dmHistorySpy{},
		stats:   statistics.NewCollector(statistics.Config{}),
		admin:   adminconfig.NewService(store, nil, nil),
	}
	var got []string
	b.SetDatabaseHealth(func(op string, err error) {
		outcome := "ok"
		if err != nil {
			outcome = "failed"
		}
		got = append(got, op+" "+outcome)
	})
	bh.Use(b.collectChatCatalog, b.accessGate)
	bh.Handle(func(*th.Context, tg.Update) error { return nil })
	_ = bh.BaseGroup().HandleUpdate(ctx, nil, update)

	return got
}

func TestIngressReportsDatabaseHealth(t *testing.T) {
	failure := errors.New("disk I/O error")

	got := databaseReports(context.Background(), t, &healthStore{}, dmPrivateUpdate(2, "hi"))
	if want := []string{"chat_catalog ok", "access_check ok"}; !slices.Equal(got, want) {
		t.Errorf("healthy: %v, want %v", got, want)
	}

	got = databaseReports(context.Background(), t, &healthStore{upsertErr: failure, policyErr: failure}, dmPrivateUpdate(2, "hi"))
	if want := []string{"chat_catalog failed", "access_check failed"}; !slices.Equal(got, want) {
		t.Errorf("failing: %v, want %v", got, want)
	}

	// An admin's private chat is allowed without reading the database.
	got = databaseReports(context.Background(), t, &healthStore{}, dmPrivateUpdate(7, "hi"))
	if want := []string{"chat_catalog ok"}; !slices.Equal(got, want) {
		t.Errorf("admin DM: %v, want %v", got, want)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	got = databaseReports(cancelled, t, &healthStore{upsertErr: context.Canceled, policyErr: context.Canceled}, dmPrivateUpdate(2, "hi"))
	if len(got) != 0 {
		t.Errorf("cancelled: %v, want nothing", got)
	}
}
