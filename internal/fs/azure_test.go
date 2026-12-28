package fs

import (
	"context"
	"errors"
	"testing"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/azuretest"
)

func TestAzureJournalAzurite(t *testing.T) {
	az := azuretest.Start(t)
	for _, v := range []string{"0", "1"} {
		b, err := storage.NewAzureBackend(azuretest.URL+"v"+v, storage.AzureOptions{Accounts: map[string]storage.AzureAccount{
			azuretest.Account: {Server: &az.Endpoint, Credentials: &storage.AzureCredentials{AccountKey: az.Key}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var sb *Superblock
		var opts Options
		if v == "0" {
			opts = repoWithFile(t, b, "original", []byte("keep"))
			sb = openTransactionTest(t, &opts)
		} else {
			sb, opts = snapshotFixture(t, b, true)
		}
		tx, err := sb.beginTransaction(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		data := []byte("unfinished backup")
		if _, err = tx.work.storeBlock(archiveformat.BlockID(sb.Version, data), data); err != nil {
			t.Fatal(err)
		}
		if err = tx.flushPending(); err != nil {
			t.Fatal(err)
		}
		plan, err := readJournal(sb.storage)
		if err != nil || plan.Batches == nil || plan.Batches.Count != 1 {
			t.Fatalf("journal: %+v %v", plan, err)
		}
		// An interrupted writer leaves an unpublished transaction and the
		// next writer can acquire the leases once they have expired.
		if err = tx.lock.Release(); err != nil {
			t.Fatal(err)
		}
		if v == "1" {
			sb.options.NoAutoRecover = true
			if _, err = sb.startTransaction(context.Background(), "merge"); !errors.Is(err, ErrRecovery) {
				t.Fatalf("recovery disabled: %v", err)
			}
			sb.options.NoAutoRecover = false
			next, err := sb.startTransaction(context.Background(), "merge")
			if err != nil {
				t.Fatal(err)
			}
			if err := next.lock.Release(); err != nil {
				t.Fatal(err)
			}
		} else if n, err := Recover(&opts, ""); err != nil || n != 1 {
			t.Fatalf("recover: %d %v", n, err)
		}
		if n, err := Recover(&opts, ""); err != nil || n != 0 {
			t.Fatalf("repeat recovery: %d %v", n, err)
		}
		checkMergedRepo(t, opts)
	}
}
