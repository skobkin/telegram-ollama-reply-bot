package app

import (
	"context"

	"telegram-ollama-reply-bot/internal/llm"
	psqlite "telegram-ollama-reply-bot/internal/persistence/sqlite"
	"telegram-ollama-reply-bot/internal/statistics"
)

// statisticsSnapshotStore adapts the SQLite store to the plain-parameter
// storage interface of the statistics persister, so the statistics package
// never imports the persistence layer.
type statisticsSnapshotStore struct {
	store *psqlite.Store
}

var _ statistics.SnapshotStore = statisticsSnapshotStore{}

func (s statisticsSnapshotStore) LoadSnapshotMeta(ctx context.Context, dataset string) (statistics.SnapshotMeta, bool, error) {
	meta, ok, err := s.store.LoadStatisticsSnapshotMeta(ctx, dataset)
	if err != nil || !ok {
		return statistics.SnapshotMeta{}, ok, err
	}

	return statistics.SnapshotMeta{
		FormatVersion: meta.FormatVersion,
		Pair:          statistics.PersistPair{Generation: meta.Generation, Revision: meta.Revision},
		PayloadBytes:  meta.PayloadBytes,
		SavedAt:       meta.SavedAt,
	}, true, nil
}

func (s statisticsSnapshotStore) LoadSnapshotPayload(ctx context.Context, dataset string) ([]byte, error) {
	return s.store.LoadStatisticsSnapshotPayload(ctx, dataset)
}

func (s statisticsSnapshotStore) SaveSnapshot(ctx context.Context, row statistics.SnapshotRow) (bool, error) {
	return s.store.SaveStatisticsSnapshot(ctx, psqlite.StatisticsSnapshotRow{
		Dataset:       row.Dataset,
		FormatVersion: row.FormatVersion,
		Generation:    row.Pair.Generation,
		Revision:      row.Pair.Revision,
		Payload:       row.Payload,
		SavedAt:       row.SavedAt,
	})
}

func (s statisticsSnapshotStore) QuarantineSnapshot(ctx context.Context, dataset string) error {
	return s.store.QuarantineStatisticsSnapshot(ctx, dataset)
}

// newStatisticsPersister registers every persistent statistics dataset of the
// collector with one persister. A new dataset is added here and nowhere else.
func newStatisticsPersister(cfg statistics.PersisterConfig, c *statistics.Collector) *statistics.Persister {
	return statistics.NewPersister(cfg, c.InteractionDataset(), c.ToolDataset(), c.LLMDataset())
}

// connectLLMMetrics makes the collector the request observer of the given
// services; nil services (an absent dedicated image endpoint) are skipped.
func connectLLMMetrics(c *statistics.Collector, services ...*llm.Service) {
	for _, service := range services {
		if service != nil {
			service.SetObserver(c)
		}
	}
}
