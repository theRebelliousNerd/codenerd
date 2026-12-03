package prompt

import (
	"database/sql"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompilerRegistrations_UseLiteralDatabaseFilename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not permit ? in filenames")
	}
	t.Chdir(t.TempDir())
	for dsn, marker := range map[string]string{
		"corpus.db":                "decoy",
		"file:corpus.db%3Fliteral": "literal",
	} {
		db, err := sql.Open("sqlite3", dsn)
		require.NoError(t, err)
		_, err = db.Exec(`CREATE TABLE marker(name TEXT)`)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO marker VALUES(?)`, marker)
		require.NoError(t, err)
		require.NoError(t, db.Close())
	}

	compiler, err := NewJITPromptCompiler()
	require.NoError(t, err)
	defer compiler.Close()
	const path = "corpus.db?literal"
	require.NoError(t, compiler.RegisterDB("project", path))
	require.NoError(t, RegisterAgentDBWithJIT(compiler, "registered", path))
	release, err := compiler.AcquireShardDB("leased", path)
	require.NoError(t, err)
	defer release()

	for name, db := range map[string]*sql.DB{
		"project":    compiler.projectDB,
		"registered": compiler.shardDBs["registered"].db,
		"leased":     compiler.shardDBs["leased"].db,
	} {
		t.Run(name, func(t *testing.T) {
			var value string
			require.NoError(t, db.QueryRow(`SELECT name FROM marker`).Scan(&value))
			require.Equal(t, "literal", value)
			_, err := db.Exec(`UPDATE marker SET name = ?`, value)
			require.NoError(t, err, "registration preserves writable corpus handles")
		})
	}
}
