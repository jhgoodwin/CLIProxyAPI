//go:build linux && cgo

package main

import (
	"reflect"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestOverrideSlicesAreCopied(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	if err := configureCatalog([]byte("capabilities:\n  model:\n    input_modalities: [text]\n    reasoning:\n      supported: true\n      effort_levels: [low]\n")); err != nil {
		t.Fatal(err)
	}
	first := []pluginapi.CatalogModel{{ID: "model"}}
	applyOverrides(first)
	first[0].Capabilities.InputModalities[0] = "mutated"
	first[0].Capabilities.Reasoning.EffortLevels[0] = "mutated"
	second := []pluginapi.CatalogModel{{ID: "model"}}
	applyOverrides(second)
	if !reflect.DeepEqual(second[0].Capabilities.InputModalities, []string{"text"}) ||
		!reflect.DeepEqual(second[0].Capabilities.Reasoning.EffortLevels, []string{"low"}) {
		t.Fatalf("override slices shared: %+v", second[0].Capabilities)
	}
}

func TestOverrideSnapshotCoherence(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	first := []byte("operations:\n  model: [chat]\ncapabilities:\n  model:\n    context_window: 1\n")
	second := []byte("operations:\n  model: [embedding]\ncapabilities:\n  model:\n    context_window: 2\n")
	if err := configureCatalog(first); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var reconfigurer sync.WaitGroup
	reconfigurer.Add(1)
	go func() {
		defer reconfigurer.Done()
		for index := 0; ; index++ {
			select {
			case <-stop:
				return
			default:
			}
			next := first
			if index%2 == 1 {
				next = second
			}
			_ = configureCatalog(next)
		}
	}()
	defer func() {
		close(stop)
		reconfigurer.Wait()
	}()
	for index := 0; index < 500; index++ {
		models := []pluginapi.CatalogModel{{ID: "model"}}
		applyOverrides(models)
		capabilities := models[0].Capabilities
		firstSnapshot := capabilities.ContextWindow == 1 && reflect.DeepEqual(capabilities.Operations, []string{"chat"})
		secondSnapshot := capabilities.ContextWindow == 2 && reflect.DeepEqual(capabilities.Operations, []string{"embedding"})
		if !firstSnapshot && !secondSnapshot {
			t.Fatalf("mixed override snapshot: context=%d operations=%v", capabilities.ContextWindow, capabilities.Operations)
		}
	}
}
