package xray

import (
	"context"
	"errors"
	"testing"
)

type fakeSystemDNS struct {
	starts, stops int
	failNext      bool
}

func (d *fakeSystemDNS) before(*Profile) error { return nil }
func (d *fakeSystemDNS) after(context.Context, *Profile) error {
	d.starts++
	if d.failNext {
		d.failNext = false
		return errors.New("DNS failed")
	}
	return nil
}
func (d *fakeSystemDNS) close() error { d.stops++; return nil }
func TestSystemDNSFailureRollsBackRunningProfile(t *testing.T) {
	p := profile(t, "", baseOutbounds, "")
	c := startCore(t, p)
	d := &fakeSystemDNS{failNext: true}
	c.systemDNS = d
	next := profile(t, "", baseOutbounds, `{"ruleTag":"new","port":80,"outboundTag":"block"}`)
	if err := c.Apply(context.Background(), next); err == nil {
		t.Fatal("DNS failure hidden")
	}
	if c.cur != p || !c.Running() {
		t.Fatal("previous profile not restored")
	}
	if d.starts != 2 || d.stops < 1 {
		t.Fatalf("DNS lifecycle: %+v", d)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}
func TestInitialSystemDNSFailureStopsXray(t *testing.T) {
	c := New("")
	d := &fakeSystemDNS{failNext: true}
	c.systemDNS = d
	if err := c.Apply(context.Background(), profile(t, "", baseOutbounds, "")); err == nil {
		t.Fatal("DNS failure hidden")
	}
	if c.Running() {
		t.Fatal("Xray left running after initial DNS failure")
	}
	if d.stops < 1 {
		t.Fatal("DNS not cleaned up")
	}
}

type beforeFailSystemDNS struct {
	beforeErr               error
	afterErr                error
	beforeCalls, afterCalls int
	closeCalls              int
	afterProfile            *Profile
}

func (d *beforeFailSystemDNS) before(*Profile) error {
	d.beforeCalls++
	return d.beforeErr
}
func (d *beforeFailSystemDNS) after(_ context.Context, p *Profile) error {
	d.afterCalls++
	d.afterProfile = p
	return d.afterErr
}
func (d *beforeFailSystemDNS) close() error { d.closeCalls++; return nil }

func TestApplyBeforeErrorReinstatesRunningProfileDNS(t *testing.T) {
	p := profile(t, "", baseOutbounds, "")
	c := startCore(t, p)
	d := &beforeFailSystemDNS{beforeErr: errors.New("restore failed after DNS cleared")}
	c.systemDNS = d
	q := profile(t, "", baseOutbounds, `{"ruleTag":"r","domain":["full:x.test"],"outboundTag":"block"}`)
	if err := c.Apply(context.Background(), q); err == nil {
		t.Fatal("expected before error")
	}
	if !c.Running() || c.cur != p {
		t.Fatalf("running profile changed: running=%v curOld=%v", c.Running(), c.cur == p)
	}
	if d.afterCalls != 1 || d.afterProfile != p {
		t.Fatalf("after calls=%d profileOld=%v", d.afterCalls, d.afterProfile == p)
	}
	if d.closeCalls != 0 {
		t.Fatalf("close called %d times", d.closeCalls)
	}
}

func TestApplyBeforeAndRecoveryErrorStopsXray(t *testing.T) {
	p := profile(t, "", baseOutbounds, "")
	c := startCore(t, p)
	d := &beforeFailSystemDNS{
		beforeErr: errors.New("before failed"),
		afterErr:  errors.New("after failed"),
	}
	c.systemDNS = d
	if err := c.Apply(context.Background(), p); err == nil {
		t.Fatal("expected joined before/after error")
	}
	if c.Running() || c.inst != nil || c.cur != nil {
		t.Fatal("Xray left running after DNS could not be reinstated")
	}
	if d.closeCalls == 0 {
		t.Fatal("system DNS was not closed when stopping Xray")
	}
}
