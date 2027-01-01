package engine

import (
	"sync"
	"testing"

	"github.com/connorhriley/kith/internal/moduleapi"
)

// Fleet registers again and sends its menu at the same moment, over separate connections.
func TestModuleRegistersWhileItsMenuIsSet(t *testing.T) {
	eng, _, _ := setupEngineAndRepo(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				if reg, err := eng.RegisterModule(moduleapi.ModuleRegistration{Name: "fleet"}); err != nil || reg.LastSeenAt == 0 {
					t.Errorf("register: %+v %v", reg, err)
				}
			}
		})
		wg.Go(func() {
			for range 200 {
				if err := eng.SetModuleUI(moduleapi.ModuleUI{Module: "fleet"}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
