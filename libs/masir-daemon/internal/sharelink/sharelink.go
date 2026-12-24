// Package sharelink converts between share links (vless://, vmess://, trojan://, ss://,
// hysteria2://, ...) and Xray outbounds. The conversion is xray-schema's, the same code
// Gozargah's other tools use, built as WebAssembly; scripts/update-link-wasm.sh refreshes
// link.wasm and records which release it is. It is LGPL-3.0 (LICENSE.txt).
package sharelink

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed link.wasm
var module []byte

const (
	maxInput = 1 << 20
	maxPages = 1024 // 64 MB; the module starts at 17
)

// RefusedError is the module's own answer about its input, in words for the person.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// Codec is one instance of the module. It is for one goroutine and one batch of work:
// starting it takes about 50 ms, and keeping it would hold its memory in an idle daemon.
type Codec struct {
	runtime                      wazero.Runtime
	memory                       api.Memory
	alloc, free, parse, generate api.Function
	panicked                     string
}

// Open starts the module. ctx bounds every later call too, so a link that never finishes
// parsing can't hang the daemon.
func Open(ctx context.Context) (*Codec, error) {
	// Interpreted: a compiled module needs memory that is writable and then executable,
	// which a hardened macOS binary and SELinux refuse, and a root daemon shouldn't want.
	c := &Codec{runtime: wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter().
		WithMemoryLimitPages(maxPages).WithCloseOnContextDone(true))}
	if err := c.start(ctx); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("start the share link parser: %w", err)
	}
	return c, nil
}

func (c *Codec) start(ctx context.Context) error {
	// The module reports a fatal error here just before it traps.
	report := func(_ context.Context, m api.Module, ptr, size uint32) {
		if b, ok := m.Memory().Read(ptr, min(size, 512)); ok {
			c.panicked = string(b)
		}
	}
	if _, err := c.runtime.NewHostModuleBuilder("scriptc").NewFunctionBuilder().WithFunc(report).Export("panic").Instantiate(ctx); err != nil {
		return err
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, c.runtime); err != nil {
		return err
	}
	// The default module config gives it no files, environment, arguments or real clock.
	mod, err := c.runtime.InstantiateWithConfig(ctx, module, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		return err
	}
	var initialize, start api.Function
	for name, f := range map[string]*api.Function{
		"_initialize": &initialize, "xray_link_init": &start,
		"scriptc_alloc": &c.alloc, "scriptc_free": &c.free,
		"xray_link_parse": &c.parse, "xray_link_generate": &c.generate,
	} {
		if *f = mod.ExportedFunction(name); *f == nil {
			return fmt.Errorf("the module doesn't export %s", name)
		}
	}
	if c.memory = mod.Memory(); c.memory == nil {
		return errors.New("the module has no memory")
	}
	if _, err := initialize.Call(ctx); err != nil {
		return err
	}
	_, err = start.Call(ctx)
	return err
}

func (c *Codec) Close() error { return c.runtime.Close(context.Background()) }

// Parse returns the outbound a share link describes, with the link's name as its tag.
func (c *Codec) Parse(ctx context.Context, link string) (json.RawMessage, error) {
	return c.call(ctx, c.parse, link)
}

// Generate returns the share link of an outbound. It reads one flat shape of the many
// Xray accepts and leaves out what it doesn't know, so callers check what comes back.
func (c *Codec) Generate(ctx context.Context, outbound json.RawMessage) (string, error) {
	raw, err := c.call(ctx, c.generate, string(outbound))
	if err != nil {
		return "", err
	}
	var link string
	if err := json.Unmarshal(raw, &link); err != nil {
		return "", err
	}
	return link, nil
}

func (c *Codec) call(ctx context.Context, fn api.Function, input string) (json.RawMessage, error) {
	if input == "" || len(input) > maxInput {
		return nil, &RefusedError{"the link is empty or too long"}
	}
	in, err := c.allocate(ctx, len(input))
	if err != nil {
		return nil, err
	}
	defer c.release(ctx, in)
	// The call writes the address and the size of its result here.
	out, err := c.allocate(ctx, 8)
	if err != nil {
		return nil, err
	}
	defer c.release(ctx, out)
	if !c.memory.WriteString(in, input) {
		return nil, errors.New("the share link parser returned a bad address")
	}
	if _, err := fn.Call(ctx, uint64(in), uint64(len(input)), uint64(out), uint64(out+4)); err != nil {
		if c.panicked != "" {
			return nil, fmt.Errorf("the share link parser failed: %s", c.panicked)
		}
		return nil, fmt.Errorf("the share link parser failed: %w", err)
	}
	ptr, ok1 := c.memory.ReadUint32Le(out)
	size, ok2 := c.memory.ReadUint32Le(out + 4)
	result, ok3 := c.memory.Read(ptr, size) // the module's own memory, until the next call
	if !ok1 || !ok2 || !ok3 {
		return nil, errors.New("the share link parser returned a bad address")
	}
	var envelope struct {
		OK    bool
		Data  json.RawMessage // a copy, so it outlives the module's memory
		Error string
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		return nil, fmt.Errorf("the share link parser returned bad JSON: %w", err)
	}
	if !envelope.OK {
		return nil, &RefusedError{envelope.Error}
	}
	return envelope.Data, nil
}

func (c *Codec) allocate(ctx context.Context, size int) (uint32, error) {
	res, err := c.alloc.Call(ctx, uint64(size))
	if err != nil {
		return 0, err
	}
	if len(res) != 1 || uint32(res[0]) == 0 {
		return 0, errors.New("the share link parser is out of memory")
	}
	return uint32(res[0]), nil
}

func (c *Codec) release(ctx context.Context, ptr uint32) { _, _ = c.free.Call(ctx, uint64(ptr)) }
