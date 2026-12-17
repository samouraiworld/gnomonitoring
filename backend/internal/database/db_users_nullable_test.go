package database_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// usersColumnNullable reports whether users.<column> accepts NULL in the test
// schema.
func usersColumnNullable(t *testing.T, db *gorm.DB, column string) bool {
	t.Helper()
	var nullable string
	require.NoError(t, db.Raw(`
		SELECT is_nullable FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = ?`, column).
		Scan(&nullable).Error)
	return nullable == "YES"
}

// uniqueEmailIndexes counts the unique indexes on users.email alone.
func uniqueEmailIndexes(t *testing.T, db *gorm.DB) int {
	t.Helper()
	var n int
	require.NoError(t, db.Raw(`
		SELECT COUNT(*) FROM pg_index x
		JOIN pg_attribute a ON a.attrelid = x.indrelid AND a.attnum = x.indkey[0]
		WHERE x.indrelid = 'users'::regclass AND x.indisunique AND NOT x.indisprimary
		  AND x.indnatts = 1 AND a.attname = 'email'`).Scan(&n).Error)
	return n
}

// A database created before wallet users had NOT NULL email and nameuser. The
// migration drops both NOT NULL, keeps the unique email index, and running it
// again changes nothing. Wallet users (NULL email) do not collide; two
// non-NULL equal emails still do.
func TestApplyUsersNullableIdentityMigration(t *testing.T) {
	db := testoutils.NewTestDB(t)
	for _, stmt := range []string{
		`ALTER TABLE users ALTER COLUMN email SET NOT NULL`,
		`ALTER TABLE users ALTER COLUMN nameuser SET NOT NULL`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	require.NoError(t, database.InsertUser("user_clerk", "same@example.com", "Clerk user", db))
	require.False(t, usersColumnNullable(t, db, "email"))

	require.NoError(t, database.ApplyUsersNullableIdentityMigration(db))
	require.NoError(t, database.ApplyUsersNullableIdentityMigration(db), "second run")

	assert.True(t, usersColumnNullable(t, db, "email"))
	assert.True(t, usersColumnNullable(t, db, "nameuser"))
	assert.Equal(t, 1, uniqueEmailIndexes(t, db), "email stays unique")

	// Existing rows are kept as they were.
	user, err := database.GetUserById(db, "user_clerk")
	require.NoError(t, err)
	require.NotNil(t, user.Email)
	assert.Equal(t, "same@example.com", *user.Email)

	// Wallet users have NULL email: any number of them fit.
	require.NoError(t, database.InsertWalletUser("g1first", db))
	require.NoError(t, database.InsertWalletUser("g1second", db))
	// A non-NULL email is still unique, as before.
	require.Error(t, database.InsertUser("user_other", "same@example.com", "Other", db))
}

// A database created by this version has the new shape straight away.
func TestNewSchemaUsersNullable(t *testing.T) {
	db := testoutils.NewTestDB(t)
	assert.Equal(t, 1, uniqueEmailIndexes(t, db))
	assert.True(t, usersColumnNullable(t, db, "email"))
	assert.True(t, usersColumnNullable(t, db, "nameuser"))
}
