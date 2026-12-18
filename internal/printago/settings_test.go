package printago_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/bandesz/printago-buddy/internal/printago"
)

type settingsClient struct {
	snapshotClient
	reads atomic.Int32
	read  func(int32) (printago.StoreSettings, error)
}

func (c *settingsClient) GetStoreSettings(context.Context) (printago.StoreSettings, error) {
	return c.read(c.reads.Add(1))
}
func (c *settingsClient) UpdateStoreSettings(context.Context, printago.StoreSettingsUpdate) error {
	return nil
}

func TestSettingsCoalesce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		api := &settingsClient{read: func(int32) (printago.StoreSettings, error) {
			<-release
			return printago.StoreSettings{ProcessLowPriorityJobs: true}, nil
		}}
		store := printago.NewStore(api)
		go store.Run(t.Context())
		for range 3 {
			go func() {
				got, err := store.GetStoreSettings(t.Context())
				if err != nil || !got.ProcessLowPriorityJobs {
					t.Errorf("settings=%v err=%v", got, err)
				}
			}()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if api.reads.Load() != 1 {
			t.Errorf("reads=%d", api.reads.Load())
		}
	})
}

func TestSettingsRejectObsoleteRead(t *testing.T) {
	for _, trigger := range []string{"write", "reconnect"} {
		t.Run(trigger, func(t *testing.T) {
			release := make(chan struct{})
			started := make(chan struct{})
			api := &settingsClient{read: func(n int32) (printago.StoreSettings, error) {
				if n == 1 {
					close(started)
					<-release
				}
				return printago.StoreSettings{ProcessLowPriorityJobs: n > 1}, nil
			}}
			store := printago.NewStore(api)
			go store.Run(t.Context())
			done := make(chan error)
			go func() { _, err := store.GetStoreSettings(t.Context()); done <- err }()
			<-started
			if trigger == "write" {
				on := true
				if err := store.UpdateStoreSettings(t.Context(), printago.StoreSettingsUpdate{AutomaticQueueMatching: &on}); err != nil {
					t.Fatal(err)
				}
			} else {
				store.ConnectionLost()
				store.Connected(t.Context())
			}
			close(release)
			if !errors.Is(<-done, context.Canceled) || api.reads.Load() != 2 || !store.Snapshot().LowPriority {
				t.Errorf("expected obsolete read and replacement, reads=%d", api.reads.Load())
			}
		})
	}
}
