//go:build cgo

package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openContentHashFixture(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestContentHashBackfillReadsAfterWriterAdmission(t *testing.T) {
	for _, local := range []bool{false, true} {
		name := "migration"
		if local {
			name = "startup"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "knowledge.db")
			db := openContentHashFixture(t, path)
			_, err := db.Exec(`PRAGMA journal_mode=WAL;
				CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT, content_hash TEXT);
				INSERT INTO knowledge_atoms VALUES (1, 'old concept', 'old content', NULL), (2, 'external', 'old', ''), (3, 'deleted', 'old', NULL);`)
			require.NoError(t, err)
			writer := openContentHashFixture(t, path)

			// Both public migration and startup reach this real SQLite BEGIN
			// authorizer callback. The independent writer commits before the
			// backfill can start its write transaction.
			entered, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(resume) }) }
			defer release()
			conn, err := db.Conn(context.Background())
			require.NoError(t, err)
			err = conn.Raw(func(raw any) error {
				raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, first, _ string, _ string) int {
					if op == sqlite3.SQLITE_TRANSACTION && first == "BEGIN" {
						close(entered)
						<-resume
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			})
			require.NoError(t, err)
			require.NoError(t, conn.Close())
			type result struct {
				n   int
				err error
			}
			done := make(chan result, 1)
			go func() {
				if local {
					done <- result{err: (&LocalStore{db: db}).ensureContentHashes()}
					return
				}
				n, err := BackfillContentHashes(db)
				done <- result{n, err}
			}()
			select {
			case <-entered:
			case result := <-done:
				t.Fatalf("backfill never began its transaction: %+v", result)
			case <-time.After(5 * time.Second):
				t.Fatal("backfill did not reach SQLite transaction admission")
			}
			provided := ComputeContentHash("external", "new")
			_, err = writer.Exec(`UPDATE knowledge_atoms SET concept = 'new concept', content = 'new content' WHERE id = 1;
				UPDATE knowledge_atoms SET content = 'new', content_hash = ? WHERE id = 2;
				DELETE FROM knowledge_atoms WHERE id = 3;`, provided)
			require.NoError(t, err)
			release()
			select {
			case result := <-done:
				require.NoError(t, result.err)
				if !local {
					assert.Equal(t, 1, result.n)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("backfill did not finish after the writer committed")
			}
			var hash string
			require.NoError(t, writer.QueryRow(`SELECT content_hash FROM knowledge_atoms WHERE id=1`).Scan(&hash))
			assert.Equal(t, ComputeContentHash("new concept", "new content"), hash)
			require.NoError(t, writer.QueryRow(`SELECT content_hash FROM knowledge_atoms WHERE id=2`).Scan(&hash))
			assert.Equal(t, provided, hash)
			require.ErrorIs(t, writer.QueryRow(`SELECT content_hash FROM knowledge_atoms WHERE id=3`).Scan(&hash), sql.ErrNoRows)
		})
	}
}

func TestBackfillContentHashesReportsOnlyCommittedRows(t *testing.T) {
	db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
	_, err := db.Exec(`PRAGMA foreign_keys=ON;
		CREATE TABLE knowledge_atoms(id INTEGER PRIMARY KEY, concept TEXT, content TEXT, content_hash TEXT);
		CREATE TABLE permitted_hash_records(id INTEGER PRIMARY KEY);
		CREATE TABLE hash_records(id INTEGER REFERENCES permitted_hash_records(id) DEFERRABLE INITIALLY DEFERRED);
		INSERT INTO knowledge_atoms VALUES (1, 'alpha', 'one', NULL), (2, 'beta', 'two', NULL);
		CREATE TRIGGER record_hash AFTER UPDATE OF content_hash ON knowledge_atoms
		BEGIN INSERT INTO hash_records VALUES (NEW.id); END;`)
	require.NoError(t, err)
	count, err := BackfillContentHashes(db)
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintForeignKey, sqliteErr.ExtendedCode)
	require.Zero(t, count)
	var persisted int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NOT NULL`).Scan(&persisted))
	require.Zero(t, persisted)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM hash_records`).Scan(&persisted))
	require.Zero(t, persisted)
	_, err = db.Exec(`INSERT INTO permitted_hash_records VALUES (1), (2);`)
	require.NoError(t, err)
	count, err = BackfillContentHashes(db)
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

func TestContentHashBackfillLegacyIdentityAndNullInputs(t *testing.T) {
	for _, key := range []string{"id", "rowid"} {
		t.Run(key, func(t *testing.T) {
			for _, startup := range []bool{false, true} {
				name := "migration"
				if startup {
					name = "startup"
				}
				t.Run(name, func(t *testing.T) {
					db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
					idDefinition := ""
					if key == "id" {
						idDefinition = "id INTEGER PRIMARY KEY, "
					}
					_, err := db.Exec(`CREATE TABLE knowledge_atoms (` + idDefinition + `concept TEXT, content TEXT, content_hash TEXT)`)
					require.NoError(t, err)
					provided := ComputeContentHash("provided", "producer-validated contents")
					_, err = db.Exec(`INSERT INTO knowledge_atoms (`+key+`, concept, content, content_hash) VALUES
						(-9223372036854775808, 'minimum', 'negative', NULL), (0, '', '', ''),
						(1, NULL, 'no concept', NULL), (2, 'no content', NULL, ''),
						(3, 'provided', 'stored contents', ?), (9223372036854775807, 'maximum', 'positive', NULL)`, provided)
					require.NoError(t, err)
					if startup {
						require.NoError(t, (&LocalStore{db: db}).ensureContentHashes())
					} else {
						count, err := BackfillContentHashes(db)
						require.NoError(t, err)
						require.Equal(t, 3, count)
					}
					rows, err := db.Query(`SELECT content_hash FROM knowledge_atoms ORDER BY ` + key)
					require.NoError(t, err)
					defer rows.Close()
					var got []sql.NullString
					for rows.Next() {
						var hash sql.NullString
						require.NoError(t, rows.Scan(&hash))
						got = append(got, hash)
					}
					require.NoError(t, rows.Err())
					require.NoError(t, rows.Close())
					require.Equal(t, []sql.NullString{
						{String: ComputeContentHash("minimum", "negative"), Valid: true},
						{String: ComputeContentHash("", ""), Valid: true},
						{}, {String: "", Valid: true}, {String: provided, Valid: true},
						{String: ComputeContentHash("maximum", "positive"), Valid: true},
					}, got)
					count, err := BackfillContentHashes(db)
					require.NoError(t, err)
					require.Zero(t, count)
				})
			}
		})
	}
}

func TestContentHashBackfillSkipsRefusedRows(t *testing.T) {
	db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
	_, err := db.Exec(`CREATE TABLE knowledge_atoms(id INTEGER PRIMARY KEY, concept TEXT, content TEXT, content_hash TEXT);
		INSERT INTO knowledge_atoms VALUES (1,'skip','ignored',NULL), (2,'skip','fails after write',NULL), (3,'keep','allowed',NULL);
		CREATE TRIGGER ignore_hash BEFORE UPDATE OF content_hash ON knowledge_atoms WHEN NEW.id=1
		BEGIN SELECT RAISE(IGNORE); END;
		CREATE TRIGGER refuse_hash AFTER UPDATE OF content_hash ON knowledge_atoms WHEN NEW.id=2
		BEGIN SELECT RAISE(FAIL, 'fixture refuses this hash after updating its row'); END;`)
	require.NoError(t, err)
	count, err := BackfillContentHashes(db)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	var persisted int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NOT NULL`).Scan(&persisted))
	require.Equal(t, count, persisted)
	var hash string
	require.NoError(t, db.QueryRow(`SELECT content_hash FROM knowledge_atoms WHERE id=3`).Scan(&hash))
	require.Equal(t, ComputeContentHash("keep", "allowed"), hash)
}

func TestContentHashBackfillDoesNotWriteAfterSQLiteRollsBack(t *testing.T) {
	db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
	_, err := db.Exec(`CREATE TABLE knowledge_atoms(id INTEGER PRIMARY KEY, concept TEXT, content TEXT, content_hash TEXT);
		INSERT INTO knowledge_atoms VALUES (1,'first','one',NULL), (2,'blocked','two',NULL), (3,'later','three',NULL);
		CREATE TRIGGER roll_back_hash BEFORE UPDATE OF content_hash ON knowledge_atoms WHEN NEW.id=2
		BEGIN SELECT RAISE(ROLLBACK, 'fixture aborts whole transaction'); END;`)
	require.NoError(t, err)
	count, err := BackfillContentHashes(db)
	require.ErrorContains(t, err, "fixture aborts whole transaction")
	require.Zero(t, count)
	var persisted int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NOT NULL`).Scan(&persisted))
	require.Zero(t, persisted)
}

func TestContentHashBackfillReservesWriterAndRespectsWALSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knowledge.db")
	db := openContentHashFixture(t, path)
	_, err := db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT, content_hash TEXT);
		INSERT INTO knowledge_atoms VALUES (1, 'alpha', 'one', NULL), (2, 'beta', 'two', NULL);`)
	require.NoError(t, err)
	reader := openContentHashFixture(t, path)
	snapshot, err := reader.Begin()
	require.NoError(t, err)
	defer snapshot.Rollback()
	missing := func() int {
		var count int
		require.NoError(t, snapshot.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NULL`).Scan(&count))
		return count
	}
	require.Equal(t, 2, missing())

	beforeRead, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	err = conn.Raw(func(raw any) error {
		started, observed := false, false
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, first, second, _ string) int {
			if op == sqlite3.SQLITE_TRANSACTION && first == "BEGIN" {
				started = true
			}
			if started && !observed && op == sqlite3.SQLITE_READ && first == "knowledge_atoms" && second == "content" {
				observed = true
				close(beforeRead)
				<-resume
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	done := make(chan error, 1)
	go func() {
		_, err := BackfillContentHashes(db)
		done <- err
	}()
	select {
	case <-beforeRead:
	case err := <-done:
		t.Fatalf("backfill completed before reading inside its transaction: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("backfill did not reach its transactional candidate read")
	}
	writer := openContentHashFixture(t, path)
	_, err = writer.Exec(`PRAGMA busy_timeout=0; UPDATE knowledge_atoms SET content='competing' WHERE id=1;`)
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrBusy, sqliteErr.Code)
	release()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("backfill did not complete with a separate WAL reader")
	}
	require.Equal(t, 2, missing(), "a live WAL snapshot must not see a partial backfill")
	var committed int
	require.NoError(t, writer.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NOT NULL`).Scan(&committed))
	require.Equal(t, 2, committed)
}

func TestContentHashBackfillCandidateUsesIdentityOrder(t *testing.T) {
	for _, key := range []string{"id", "_rowid_"} {
		t.Run(key, func(t *testing.T) {
			db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
			idDefinition := ""
			if key == "id" {
				idDefinition = "id INTEGER PRIMARY KEY, "
			}
			_, err := db.Exec(`CREATE TABLE knowledge_atoms (` + idDefinition + `concept TEXT, content TEXT, content_hash TEXT);
				CREATE INDEX idx_atoms_content_hash ON knowledge_atoms(content_hash);`)
			require.NoError(t, err)
			rows, err := db.Query(`EXPLAIN QUERY PLAN `+knowledgeHashCandidateQuery(key), 0)
			require.NoError(t, err)
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var node, parent, placeholder int
				var detail string
				require.NoError(t, rows.Scan(&node, &parent, &placeholder, &detail))
				plan = append(plan, detail)
			}
			require.NoError(t, rows.Err())
			require.Len(t, plan, 1)
			require.Contains(t, plan[0], "USING INTEGER PRIMARY KEY")
		})
	}
}

func TestContentHashBackfillSkipsOptionalSchemaAndHealthyReadOnlyStore(t *testing.T) {
	db := openContentHashFixture(t, filepath.Join(t.TempDir(), "knowledge.db"))
	store := &LocalStore{db: db}
	require.NoError(t, store.ensureContentHashes())
	_, err := db.Exec(`CREATE TABLE knowledge_atoms(id INTEGER PRIMARY KEY, concept TEXT, content TEXT)`)
	require.NoError(t, err)
	require.NoError(t, store.ensureContentHashes())
	_, err = db.Exec(`ALTER TABLE knowledge_atoms ADD COLUMN content_hash TEXT;
		INSERT INTO knowledge_atoms VALUES (1, 'existing', 'hash already provided', 'already provided'), (2, NULL, 'unhashable', NULL);
		PRAGMA query_only=ON;`)
	require.NoError(t, err)
	require.NoError(t, store.ensureContentHashes())
	count, err := BackfillContentHashes(db)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestComputeContentHashPreservesLegacyDigest(t *testing.T) {
	// hashlib.sha256(b'editor\x00::list\xc3\xa9\xff').hexdigest()
	require.Equal(t, "5530b75ab23a0009873c8cac70e283a208badf6d84ed2f2caaac8eef104789ae", ComputeContentHash("editor\x00", "listé\xff"))
}

func TestLocalStoreOpensWhenOptionalHashBackfillFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knowledge.db")
	db := openContentHashFixture(t, path)
	_, err := db.Exec(`CREATE TABLE knowledge_atoms (
		id INTEGER PRIMARY KEY, concept TEXT NOT NULL, content TEXT NOT NULL,
		confidence REAL, content_hash TEXT, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
		INSERT INTO knowledge_atoms (concept, content, confidence) VALUES ('legacy', 'keep recallable', 1.0);
		CREATE TRIGGER refuse_hash BEFORE UPDATE OF content_hash ON knowledge_atoms
		BEGIN SELECT RAISE(ROLLBACK, 'fixture aborts optional hash maintenance'); END;`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	store, err := NewLocalStore(path)
	require.NoError(t, err)
	defer store.Close()
	atoms, err := store.GetKnowledgeAtoms("legacy")
	require.NoError(t, err)
	require.Len(t, atoms, 1)
	require.Equal(t, "keep recallable", atoms[0].Content)
	var hash sql.NullString
	require.NoError(t, store.db.QueryRow(`SELECT content_hash FROM knowledge_atoms`).Scan(&hash))
	require.False(t, hash.Valid)
}
