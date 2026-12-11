package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type fakeModelNames struct {
	names []string
	err   error
	calls int
}

func (f *fakeModelNames) ListModels(context.Context) ([]string, error) {
	f.calls++

	return f.names, f.err
}

func TestWebModelListerRoutesFieldsToTheirBackend(t *testing.T) {
	t.Parallel()

	chat := &fakeModelNames{names: []string{"chat-a"}}
	image := &fakeModelNames{names: []string{"vision-a"}}
	decision := &fakeModelNames{names: []string{"tiny"}}
	imageGen := &fakeModelNames{names: []string{"draw"}}

	lister := newWebModelLister(chat, image, decision, imageGen)

	for field, want := range map[string][]string{
		"chat_model":              {"chat-a"},
		"summarize_model":         {"chat-a"},
		"image_recognition_model": {"vision-a"},
		"systemone_model":         {"tiny"},
		"image_generation_model":  {"draw"},
	} {
		got, err := lister.ListModels(context.Background(), field)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, %v; want %v", field, got, err, want)
		}
	}

	if chat.calls != 2 {
		t.Errorf("chat backend asked %d times", chat.calls)
	}
}

func TestWebModelListerIsEmptyForUnknownFieldsAndMissingBackends(t *testing.T) {
	t.Parallel()

	lister := newWebModelLister(&fakeModelNames{names: []string{"x"}}, nil, nil, nil)

	for _, field := range []string{"language", "systemone_model", "image_generation_model", "image_recognition_model"} {
		got, err := lister.ListModels(context.Background(), field)
		if err != nil || len(got) != 0 {
			t.Errorf("%s = %v, %v; want an empty list without error", field, got, err)
		}
	}
}

func TestWebModelListerPassesBackendErrorsOn(t *testing.T) {
	t.Parallel()

	failing := errors.New("backend down")
	lister := newWebModelLister(&fakeModelNames{err: failing}, nil, nil, nil)

	if _, err := lister.ListModels(context.Background(), "chat_model"); !errors.Is(err, failing) {
		t.Fatalf("err = %v, want the backend's", err)
	}
}
