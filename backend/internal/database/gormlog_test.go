package database_test

import (
	"bytes"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// A failed statement is logged by GORM with its placeholders and an error
// summary: neither the bound values nor PostgreSQL's detail (both quote the
// webhook URL and its token) reach the log, and the line names the caller.
func TestGormLogger_FailedStatementHidesValues(t *testing.T) {
	db := testoutils.NewTestDB(t)
	const token = "tOkEn-SeCrEt"
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	err := db.Create(&database.WebhookGovDAO{UserID: "u", URL: "https://discord.com/api/webhooks/1/" + token, Type: "not-a-type"}).Error
	require.Error(t, err, "the type CHECK constraint refuses the row")

	out := buf.String()
	assert.NotContains(t, out, token)
	assert.Contains(t, out, "SQLSTATE 23514")
	assert.Contains(t, out, "$1")
	assert.Contains(t, out, "gormlog_test.go")
}
