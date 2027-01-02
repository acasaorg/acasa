package space

import (
	"errors"
	"testing"
)

func TestWatch(t *testing.T) {
	ctx, stop := Watch(t.Context(), t.TempDir())
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	if err := stop(); err != nil && !errors.Is(err, ErrFull) {
		t.Error(err)
	}
	if ctx.Err() == nil {
		t.Error("it goes on watching")
	}
}
