package stations

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestMemoryCreateAndGet(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	s := testStation(t, 1, "TANZILREOTI", "Reoti")

	if err := repo.Create(ctx, s); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if got, err := repo.GetByID(ctx, s.ID); err != nil || got != s {
		t.Fatalf("GetByID() = %v, %v", got, err)
	}
	if got, err := repo.GetByCode(ctx, s.Code); err != nil || got != s {
		t.Fatalf("GetByCode() = %v, %v", got, err)
	}
	if _, err := repo.GetByID(ctx, StationID{}); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("GetByID(unknown) error = %v", err)
	}
	if _, err := repo.GetByCode(ctx, "TANZILNOPE"); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("GetByCode(unknown) error = %v", err)
	}
}

func TestMemoryCreateConflicts(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	first := testStation(t, 1, "TANZILREOTI", "Reoti")
	if err := repo.Create(ctx, first); err != nil {
		t.Fatal(err)
	}

	sameID := testStation(t, 1, "TANZILOTHER", "Other")
	if err := repo.Create(ctx, sameID); apperr.CodeOf(err) != "station_exists" {
		t.Errorf("duplicate ID error = %v", err)
	}

	sameCode := testStation(t, 2, "TANZILREOTI", "Another")
	if err := repo.Create(ctx, sameCode); apperr.CodeOf(err) != "station_code_taken" {
		t.Errorf("duplicate code error = %v", err)
	}

	sameName := testStation(t, 3, "TANZILREOTI2", "REOTI")
	if err := repo.Create(ctx, sameName); apperr.CodeOf(err) != "station_name_taken" {
		t.Errorf("duplicate name error = %v", err)
	}

	otherDistrict := testStation(t, 4, "TANZILREOTI3", "Reoti")
	otherDistrict.District = "Mau"
	if err := repo.Create(ctx, otherDistrict); err != nil {
		t.Errorf("same name in another district should be allowed: %v", err)
	}
}

func TestMemoryClosingFreesTheName(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	old := testStation(t, 1, "TANZILREOTI", "Reoti")
	if err := repo.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(ctx, old.ID, at(5)); err != nil {
		t.Fatal(err)
	}

	replacement := testStation(t, 2, "TANZILREOTI2", "Reoti")
	if err := repo.Create(ctx, replacement); err != nil {
		t.Fatalf("a closed station should free its name: %v", err)
	}
}

func TestMemoryRejectsInvalidStation(t *testing.T) {
	bad := testStation(t, 1, "bad", "Reoti")
	if err := NewMemoryRepository().Create(context.Background(), bad); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("Create(invalid) error = %v, want invalid", err)
	}
}

func TestMemoryBindingLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	s1 := testStation(t, 1, "TANZILONE", "One")
	s2 := testStation(t, 2, "TANZILTWO", "Two")
	for _, s := range []Station{s1, s2} {
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	if err := repo.BindDevice(ctx, Binding{StationID: s1.ID, DeviceID: devA, From: at(1)}); err != nil {
		t.Fatalf("BindDevice() error = %v", err)
	}
	if got, err := repo.StationForDevice(ctx, devA, at(2)); err != nil || got != s1.ID {
		t.Fatalf("StationForDevice() = %v, %v", got, err)
	}
	if _, err := repo.StationForDevice(ctx, devA, at(0)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("StationForDevice(before binding) error = %v", err)
	}

	err := repo.BindDevice(ctx, Binding{StationID: s2.ID, DeviceID: devA, From: at(3)})
	if apperr.CodeOf(err) != "binding_overlap_device" {
		t.Errorf("binding a busy device error = %v", err)
	}

	if err := repo.ReplaceDevice(ctx, s1.ID, devB, at(10)); err != nil {
		t.Fatalf("ReplaceDevice() error = %v", err)
	}
	bs, err := repo.Bindings(ctx, s1.ID)
	if err != nil || len(bs) != 2 {
		t.Fatalf("Bindings() = %v, %v", bs, err)
	}
	if bs[0].DeviceID != devA || !bs[0].To.Equal(at(10)) || bs[1].DeviceID != devB || !bs[1].To.IsZero() {
		t.Fatalf("unexpected bindings after replacement: %+v", bs)
	}

	if dev, ok := ActiveDevice(bs, at(5)); !ok || dev != devA {
		t.Errorf("ActiveDevice(day 5) = %v, %v", dev, ok)
	}
	if dev, ok := ActiveDevice(bs, at(10)); !ok || dev != devB {
		t.Errorf("ActiveDevice(day 10) = %v, %v", dev, ok)
	}
	if _, ok := ActiveDevice(bs, at(0)); ok {
		t.Error("ActiveDevice(day 0) should be empty")
	}
	if _, err := repo.StationForDevice(ctx, devA, at(11)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("replaced device should no longer resolve: %v", err)
	}
}

func TestMemoryReplaceDeviceErrors(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	s1 := testStation(t, 1, "TANZILONE", "One")
	s2 := testStation(t, 2, "TANZILTWO", "Two")
	for _, s := range []Station{s1, s2} {
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.BindDevice(ctx, Binding{StationID: s1.ID, DeviceID: devB, From: at(10)}); err != nil {
		t.Fatal(err)
	}

	if err := repo.ReplaceDevice(ctx, s1.ID, devB, at(12)); apperr.CodeOf(err) != "device_already_bound" {
		t.Errorf("replacing with the same device error = %v", err)
	}
	if err := repo.ReplaceDevice(ctx, s2.ID, devA, at(12)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("replacing on a station without a binding error = %v", err)
	}
	if err := repo.ReplaceDevice(ctx, s1.ID, devA, at(10)); apperr.CodeOf(err) != "binding_close_time_invalid" {
		t.Errorf("replacing at the binding start error = %v", err)
	}
	if err := repo.ReplaceDevice(ctx, StationID{}, devA, at(12)); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("replacing on an unknown station error = %v", err)
	}
	if err := repo.ReplaceDevice(ctx, s1.ID, "bad", at(12)); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("replacing with an invalid device ID error = %v", err)
	}
}

func TestMemoryCloseStation(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	s1 := testStation(t, 1, "TANZILONE", "One")
	s2 := testStation(t, 2, "TANZILTWO", "Two")
	for _, s := range []Station{s1, s2} {
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.BindDevice(ctx, Binding{StationID: s1.ID, DeviceID: devA, From: at(1)}); err != nil {
		t.Fatal(err)
	}

	if err := repo.Close(ctx, s2.ID, at(0)); apperr.CodeOf(err) != "station_close_time_invalid" {
		t.Errorf("closing before creation error = %v", err)
	}
	if err := repo.Close(ctx, StationID{}, at(20)); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("closing an unknown station error = %v", err)
	}
	if err := repo.Close(ctx, s1.ID, at(20)); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := repo.Close(ctx, s1.ID, at(21)); apperr.CodeOf(err) != "station_already_closed" {
		t.Errorf("closing twice error = %v", err)
	}

	bs, err := repo.Bindings(ctx, s1.ID)
	if err != nil || len(bs) != 1 || !bs[0].To.Equal(at(20)) {
		t.Fatalf("closing a station must close its binding: %v, %v", bs, err)
	}

	if err := repo.BindDevice(ctx, Binding{StationID: s1.ID, DeviceID: devB, From: at(22)}); apperr.CodeOf(err) != "station_closed" {
		t.Errorf("binding on a closed station error = %v", err)
	}
	if err := repo.BindDevice(ctx, Binding{StationID: s2.ID, DeviceID: devA, From: at(20)}); err != nil {
		t.Errorf("the freed device should be bindable elsewhere: %v", err)
	}
}

func TestMemoryBindingBeforeStationCreated(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	s := testStation(t, 1, "TANZILONE", "One")
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	err := repo.BindDevice(ctx, Binding{StationID: s.ID, DeviceID: devA, From: at(-1)})
	if apperr.CodeOf(err) != "binding_before_station" {
		t.Fatalf("error = %v, want binding_before_station", err)
	}
}

func TestMemoryHonoursCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	repo := NewMemoryRepository()
	s := testStation(t, 1, "TANZILONE", "One")

	if err := repo.Create(ctx, s); !errors.Is(err, context.Canceled) {
		t.Errorf("Create() error = %v", err)
	}
	if _, err := repo.GetByID(ctx, s.ID); !errors.Is(err, context.Canceled) {
		t.Errorf("GetByID() error = %v", err)
	}
	if err := repo.BindDevice(ctx, Binding{StationID: s.ID, DeviceID: devA, From: at(1)}); !errors.Is(err, context.Canceled) {
		t.Errorf("BindDevice() error = %v", err)
	}
}

func TestMemoryConcurrentCreates(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()

	const n = 20
	list := make([]Station, 0, n)
	for i := 0; i < n; i++ {
		list = append(list, testStation(t, byte(i+1), fmt.Sprintf("TANZILN%02d", i), fmt.Sprintf("N%02d", i)))
	}

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for _, s := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- repo.Create(ctx, s)
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Create() error = %v", err)
		}
	}
	for _, s := range list {
		if _, err := repo.GetByCode(ctx, s.Code); err != nil {
			t.Errorf("GetByCode(%s) error = %v", s.Code, err)
		}
	}
}
