package database

import (
	"errors"
	"strings"
	"testing"
)

func TestCommitOutcomeUnknown(t *testing.T) {
	err := commitError("save fixture", errors.New("private driver details"))
	if !errors.Is(err, ErrCommitOutcomeUnknown) || strings.Contains(err.Error(), "private") {
		t.Fatalf("unconfirmed commit result = %v", err)
	}
}
