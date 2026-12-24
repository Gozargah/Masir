package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/xtls/xray-core/app/observatory"
	"github.com/xtls/xray-core/app/observatory/burst"
	"github.com/xtls/xray-core/common"
	"google.golang.org/protobuf/proto"
)

// observer is one of Xray's own observatories.
type observer interface {
	common.Runnable
	observatory.Observatory
}

// liveObservatory is the observatory every native balancer refers to.
// Individual native observers can be started and replaced behind it.
type liveObservatory struct {
	mu      sync.RWMutex
	current map[string]observer
}

func (*liveObservatory) Start() error { return nil }

func (o *liveObservatory) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	var err error
	for _, observer := range o.current {
		err = errors.Join(err, observer.Close())
	}
	o.current = nil
	return err
}

func (o *liveObservatory) GetObservation(ctx context.Context) (proto.Message, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	result := &observatory.ObservationResult{}
	for _, observer := range o.current {
		report, err := observer.GetObservation(ctx)
		if err != nil {
			continue // a failed probe source must leave other profiles usable
		}
		if observed, ok := report.(*observatory.ObservationResult); ok {
			result.Status = append(result.Status, observed.Status...)
		}
	}
	return result, nil
}

// configure runs under Core.mu. Keep unchanged observers and their probe history.
func (o *liveObservatory) configure(inst *instance, p *Profile) error {
	next := make(map[string]observer, len(p.observers))
	var started []observer
	for _, spec := range p.observers {
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		key := string(raw)
		if next[key] != nil {
			continue
		}
		if previous := o.current[key]; previous != nil {
			next[key] = previous
			continue
		}
		observer, err := startObserver(inst, raw)
		if err != nil {
			for _, added := range started {
				_ = added.Close()
			}
			return err
		}
		started = append(started, observer)
		next[key] = observer
	}
	o.mu.Lock()
	for key, observer := range o.current {
		if next[key] == nil {
			next[key] = observer
		}
	}
	o.current = next
	o.mu.Unlock()
	return nil
}

func (o *liveObservatory) retain(p *Profile) {
	keep := make(map[string]bool, len(p.observers))
	for _, spec := range p.observers {
		keep[string(marshal(spec))] = true
	}
	var removed []observer
	o.mu.Lock()
	for key, observer := range o.current {
		if !keep[key] {
			delete(o.current, key)
			removed = append(removed, observer)
		}
	}
	o.mu.Unlock()
	for _, observer := range removed {
		_ = observer.Close()
	}
}

func startObserver(inst *instance, raw []byte) (observer, error) {
	cfg, err := loadConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for _, app := range cfg.App {
		settings, err := app.GetInstance()
		if err != nil {
			return nil, err
		}
		var o observer
		switch settings := settings.(type) {
		case *observatory.Config:
			if settings.ProbeInterval != 0 {
				// Xray uses zero for its default and waits for positive intervals.
				settings.ProbeInterval = max(settings.ProbeInterval, int64(time.Second))
			}
			o = observatory.New(inst.Ctx, settings, inst.Outbound, inst.Dispatcher)
		case *burst.Config:
			o = burst.New(inst.Ctx, settings, inst.Outbound, inst.Dispatcher)
		default:
			continue
		}
		if err := o.Start(); err != nil {
			_ = o.Close()
			return nil, err
		}
		return o, nil
	}
	return nil, fmt.Errorf("missing Xray observatory configuration")
}
