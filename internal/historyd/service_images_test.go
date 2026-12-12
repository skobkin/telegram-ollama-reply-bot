package historyd

import (
	"reflect"
	"testing"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
)

func TestImageCacheHitAndMiss(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	ctx := t.Context()
	hit := &historydv1.ImageMeta{FileId: "file-a", FileUniqueId: "uniq-a", Width: 10, Height: 20, FileSize: 300}
	miss := &historydv1.ImageMeta{FileUniqueId: "uniq-missing"}

	if _, err := c.images.Set(ctx, connect.NewRequest(&historydv1.ImageSetRequest{Meta: hit, Description: "a cat"})); err != nil {
		t.Fatal(err)
	}

	got, err := c.images.Get(ctx, connect.NewRequest(&historydv1.ImageGetRequest{Meta: hit}))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Msg.GetFound() || got.Msg.GetDescription() != "a cat" {
		t.Errorf("Get hit = %v", got.Msg)
	}
	for name, meta := range map[string]*historydv1.ImageMeta{"unknown key": miss, "no meta": nil, "empty key": {}} {
		res, err := c.images.Get(ctx, connect.NewRequest(&historydv1.ImageGetRequest{Meta: meta}))
		if err != nil {
			t.Fatalf("Get %s: %v", name, err)
		}
		if res.Msg.GetFound() || res.Msg.GetDescription() != "" {
			t.Errorf("Get %s = %v, want a miss", name, res.Msg)
		}
	}

	many, err := c.images.GetMany(ctx, connect.NewRequest(&historydv1.ImageGetManyRequest{
		Metas: []*historydv1.ImageMeta{hit, miss, {}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"uniq-a": "a cat"}; !reflect.DeepEqual(many.Msg.GetDescriptions(), want) {
		t.Errorf("GetMany = %v, want %v", many.Msg.GetDescriptions(), want)
	}

	stats, err := c.images.Stats(ctx, connect.NewRequest(&historydv1.ImageStatsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	st := stats.Msg.GetStats()
	if st.GetEntries() != 1 || st.GetApproxBytes() <= 0 || st.GetHits() < 2 || st.GetMisses() < 1 {
		t.Errorf("image stats = %v", st)
	}
}
