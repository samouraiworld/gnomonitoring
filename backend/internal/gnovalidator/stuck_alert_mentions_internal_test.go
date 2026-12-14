package gnovalidator

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/chainquery"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestStuckAlertTagsChainContacts checks the "Blockchain stuck" alert goes
// out through the path that tags the contacts of the chain's validators.
func TestStuckAlertTagsChainContacts(t *testing.T) {
	assert.Equal(t, reflect.ValueOf(internal.SendChainAlertWithMentions).Pointer(),
		reflect.ValueOf(sendStuckAlert).Pointer(),
		"the stuck alert must tag the contacts of the chain's validators")

	var mu sync.Mutex
	var sent []internal.AlertData
	orig := sendStuckAlert
	sendStuckAlert = func(chainID string, d internal.AlertData, _ *gorm.DB) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, d)
		return nil
	}
	t.Cleanup(func() { sendStuckAlert = orig })

	db := testoutils.NewTestDB(t)
	setStagnationFirstAlertSecondsForTest(t, 1)
	chainID := "test-stuck-mentions"

	client := newStagnationTestClient([]int64{3, 3, 3})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		// Let the monitor goroutine exit before the hook is restored.
		time.Sleep(300 * time.Millisecond)
	}()
	CollectParticipation(ctx, db, chainID, chainquery.Client{RPCClient: client})

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) >= 1
	}, 20*time.Second, 20*time.Millisecond, "a stalled chain must raise 'Blockchain stuck'")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, chainID, sent[0].ChainID)
	assert.Equal(t, internal.AlertCritical, sent[0].Level)
	assert.Equal(t, "Blockchain stuck", sent[0].Title)
}
