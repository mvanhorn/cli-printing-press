package appsniff

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDesktopInfoPlistReadIsBounded(t *testing.T) {
	t.Parallel()

	const plist = `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.example.bounded</string></dict></plist>`
	newApp := func(t *testing.T) (string, string) {
		t.Helper()
		app := filepath.Join(t.TempDir(), "Example.app")
		require.NoError(t, os.MkdirAll(filepath.Join(app, "Contents"), 0o755))
		return app, filepath.Join(app, "Contents", "Info.plist")
	}

	t.Run("regular file is parsed", func(t *testing.T) {
		app, path := newApp(t)
		require.NoError(t, os.WriteFile(path, []byte(plist), 0o644))
		res, err := DiscoverDesktopApp(app, Options{})
		require.NoError(t, err)
		assert.Equal(t, "com.example.bounded", res.Meta.BundleID)
		assert.Empty(t, res.Warnings)
	})
	t.Run("symlink is refused", func(t *testing.T) {
		app, path := newApp(t)
		outside := filepath.Join(t.TempDir(), "outside.plist")
		require.NoError(t, os.WriteFile(outside, []byte(plist), 0o644))
		if err := os.Symlink(outside, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		res, err := DiscoverDesktopApp(app, Options{})
		require.NoError(t, err)
		assert.Empty(t, res.Meta.BundleID)
		assert.Contains(t, strings.Join(res.Warnings, "\n"), "not a regular file")
	})
	t.Run("oversized file is refused", func(t *testing.T) {
		app, path := newApp(t)
		require.NoError(t, os.WriteFile(path, []byte(plist), 0o644))
		require.NoError(t, os.Truncate(path, maxInfoPlistBytes+1))
		res, err := DiscoverDesktopApp(app, Options{})
		require.NoError(t, err)
		assert.Empty(t, res.Meta.BundleID)
		assert.Contains(t, strings.Join(res.Warnings, "\n"), "byte limit")
	})
}

// repeatDEXClass appends a class_defs table whose entries all reuse the
// annotation directory of the DEX's first class.
func repeatDEXClass(dex []byte, count int) []byte {
	classDefsOff := binary.LittleEndian.Uint32(dex[100:104])
	classDef := bytes.Clone(dex[classDefsOff : classDefsOff+32])
	out := bytes.Clone(dex)
	binary.LittleEndian.PutUint32(out[96:100], uint32(count))
	binary.LittleEndian.PutUint32(out[100:104], uint32(len(out)))
	return append(out, bytes.Repeat(classDef, count)...)
}

func TestDEXRepeatedAnnotationDirectoryIsReadOnce(t *testing.T) {
	t.Parallel()

	anns, _, err := ExtractDEXRetrofitEndpoints(repeatDEXClass(buildSyntheticFormDEX(t), 5000))
	require.NoError(t, err)
	assert.Len(t, anns, 1)
}

func TestDEXOverlappingAnnotationDirectoriesHitTheLimit(t *testing.T) {
	t.Parallel()

	// Overlapping directories sit at distinct offsets, so only the shared
	// limits stop them. Each covers thousands of copies of one method entry.
	dex := buildSyntheticFormDEX(t)
	annDirOff := binary.LittleEndian.Uint32(dex[binary.LittleEndian.Uint32(dex[100:104])+20:])
	methodEntry := bytes.Clone(dex[annDirOff+16 : annDirOff+24])

	const classes, methods = 2000, 4000
	dirBase := len(dex)
	// Each 8-byte slot is a method entry; directories start every 16 bytes in
	// a header region and skip to the shared entries through fields_size.
	headers := make([]byte, classes*16)
	for i := range classes {
		h := headers[i*16:]
		binary.LittleEndian.PutUint32(h[4:], uint32((classes-1-i)*2))
		binary.LittleEndian.PutUint32(h[8:], methods)
	}
	dex = append(dex, headers...)
	dex = append(dex, bytes.Repeat(methodEntry, methods)...)
	classDefsOff := len(dex)
	defs := make([]byte, classes*32)
	for i := range classes {
		binary.LittleEndian.PutUint32(defs[i*32+20:], uint32(dirBase+i*16))
	}
	dex = append(dex, defs...)
	binary.LittleEndian.PutUint32(dex[96:100], classes)
	binary.LittleEndian.PutUint32(dex[100:104], uint32(classDefsOff))

	anns, strs, err := ExtractDEXRetrofitEndpoints(dex)
	require.ErrorIs(t, err, errDEXAnnotationLimit)
	assert.NotEmpty(t, strs)
	assert.NotEmpty(t, anns)
	assert.LessOrEqual(t, len(anns), maxDEXRetrofitRecords)
}

type hermesEntry struct {
	text  string
	utf16 bool
}

func buildSyntheticHermes(version uint32, entries []hermesEntry) []byte {
	var small, overflow, storage bytes.Buffer
	for _, e := range entries {
		raw, length, flag := []byte(e.text), len(e.text), uint32(0)
		if e.utf16 {
			units := utf16.Encode([]rune(e.text))
			raw, length, flag = nil, len(units), 1
			for _, u := range units {
				raw = binary.LittleEndian.AppendUint16(raw, u)
			}
		}
		offset := uint32(storage.Len())
		storage.Write(raw)
		if length >= hermesOverflowLength {
			_ = binary.Write(&small, binary.LittleEndian, flag|uint32(overflow.Len()/8)<<1|uint32(hermesOverflowLength)<<24)
			_ = binary.Write(&overflow, binary.LittleEndian, []uint32{offset, uint32(length)})
			continue
		}
		_ = binary.Write(&small, binary.LittleEndian, flag|offset<<1|uint32(length)<<24)
	}
	const functions, kinds, identifiers = 2, 1, 3
	out := make([]byte, hermesHeaderSize+functions*hermesSmallFuncHeaderSize+kinds*4+identifiers*4)
	binary.LittleEndian.PutUint64(out, hermesMagic)
	for off, v := range map[int]int{
		8: int(version), 40: functions, 44: kinds, 48: identifiers,
		52: len(entries), 56: overflow.Len() / 8, 60: storage.Len(),
	} {
		binary.LittleEndian.PutUint32(out[off:], uint32(v))
	}
	out = append(out, small.Bytes()...)
	out = append(out, overflow.Bytes()...)
	return append(out, storage.Bytes()...)
}

func TestHermesStringTableKeepsBoundaries(t *testing.T) {
	t.Parallel()

	long := "https://api.example-hermes.test/v1/" + strings.Repeat("a", 240)
	entries := []hermesEntry{
		{text: "https://api.example-hermes.test/v1/users"},
		{text: "/v1/sessions/{id}"},
		{text: "authorization"},
		{text: long},
		{text: "https://api.example-hermes.test/v1/caf\u00e9", utf16: true},
	}
	want := make([]string, len(entries))
	for i, e := range entries {
		want[i] = e.text
	}

	assert.Equal(t, want, ExtractHermesStrings(buildSyntheticHermes(94, entries)))

	// An unknown version, or an entry outside string storage, uses the scan.
	for name, data := range map[string][]byte{
		"unsupported version": buildSyntheticHermes(200, entries[:1]),
		"entry out of bounds": func() []byte {
			d := buildSyntheticHermes(94, entries[:1])
			binary.LittleEndian.PutUint32(d[60:], 4)
			return d
		}(),
	} {
		_, ok := parseHermesStringTable(data)
		assert.False(t, ok, name)
		assert.Contains(t, strings.Join(ExtractHermesStrings(data), "\n"), entries[0].text, name)
	}
}

func TestAbsoluteRetrofitURLKeepsParams(t *testing.T) {
	t.Parallel()

	// Swap the relative path for an absolute URL by adding a longer string.
	dex := buildSyntheticFormDEX(t)
	const target = "https://api.example-vendor.test/v1/login"
	stringIDsOff := binary.LittleEndian.Uint32(dex[60:64])
	binary.LittleEndian.PutUint32(dex[stringIDsOff+4*4:], uint32(len(dex)))
	dex = append(dex, byte(len(target)))
	dex = append(dex, target...)
	dex = append(dex, 0)

	check := func(t *testing.T, path string) {
		t.Helper()
		res, err := DiscoverAndroid(path, Options{})
		require.NoError(t, err)
		require.Len(t, res.Endpoints, 1)
		ep := res.Endpoints[0]
		assert.Equal(t, "POST", ep.Method)
		assert.Equal(t, "/v1/login", ep.Path)
		assert.Equal(t, "https://api.example-vendor.test", ep.BaseURL)
		assert.Equal(t, "application/x-www-form-urlencoded", ep.RequestContentType)
		assert.Equal(t, []EndpointParam{{Name: "grant_type", In: ParamInBody, Type: "string"}}, ep.Params)
	}
	t.Run("apk", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.apk")
		require.NoError(t, os.WriteFile(path, buildZipBytes(t, map[string][]byte{"classes.dex": dex}), 0o644))
		check(t, path)
	})
	t.Run("unpacked dir", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "classes.dex"), dex, 0o644))
		check(t, dir)
	})
}

func TestAppBundleModuleAssetsAreScanned(t *testing.T) {
	t.Parallel()

	js := []byte(`fetch("https://api.example-bundle.test/v1/orders", { method: "POST" });`)
	for name, asset := range map[string]string{"app.apk": "assets/public/main.js", "app.aab": "base/assets/public/main.js"} {
		path := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(path, buildZipBytes(t, map[string][]byte{asset: js}), 0o644))
		res, err := DiscoverAndroid(path, Options{})
		require.NoError(t, err)
		require.Len(t, res.Endpoints, 1, name)
		assert.Equal(t, "/v1/orders", res.Endpoints[0].Path, name)
	}
}

func TestAuditCLICountsUnprefixedRoutes(t *testing.T) {
	t.Parallel()

	cliDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cliDir, "internal", "cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cliDir, "internal", "cli", "tasks.go"), []byte(`package cli
func list() { _ = "/projects"; path := "/projects/{projectId}/tasks"; _ = path }
`), 0o644))

	audit, err := AuditCLI(cliDir, &DiscoveryResult{Endpoints: []Endpoint{
		{Method: "GET", Path: "/projects"},
		{Method: "GET", Path: "/projects/{id}/tasks"},
		{Method: "GET", Path: "/projects/{id}/members"},
	}})
	require.NoError(t, err)
	assert.Equal(t, 2, audit.CoveredCount)
	require.Len(t, audit.MissingEndpoints, 1)
	assert.Equal(t, "/projects/{id}/members", audit.MissingEndpoints[0].Path)
}

func TestReconcileConfirmsStaticGRPCEndpoint(t *testing.T) {
	t.Parallel()

	const origin = "https://api.example-grpc.test"
	har := `{"log":{"entries":[
		{"request":{"method":"POST","url":"` + origin + `/pb.api.v1.RideService/Get","headers":[{"name":"Authorization","value":"Bearer x"}]},"response":{"status":200,"content":{"mimeType":"application/grpc"}}},
		{"request":{"method":"POST","url":"` + origin + `/pb.api.v1.RideService/New","headers":[]},"response":{"status":200,"content":{"mimeType":"application/grpc"}}}
	]}}`
	harPath := filepath.Join(t.TempDir(), "grpc.har")
	require.NoError(t, os.WriteFile(harPath, []byte(har), 0o644))

	res := &DiscoveryResult{
		PrimaryBaseURL: origin,
		GRPCEndpoints: []Endpoint{
			{Method: "POST", Path: "/pb.api.v1.RideService/Get", Host: "api.example-grpc.test", BaseURL: origin, Protocol: ProtocolGRPC, Source: "dex", Confidence: ConfidenceMedium},
			{Method: "POST", Path: "/pb.api.v1.RideService/Unseen", Host: "api.example-grpc.test", BaseURL: origin, Protocol: ProtocolGRPC, Source: "dex", Confidence: ConfidenceMedium},
		},
	}
	require.NoError(t, ReconcileWithHAR(res, harPath, Options{}))
	require.Len(t, res.GRPCEndpoints, 3)
	states := map[string]Endpoint{}
	for _, ep := range res.GRPCEndpoints {
		states[ep.Path] = ep
	}
	got := states["/pb.api.v1.RideService/Get"]
	assert.Equal(t, ReconcileConfirmed, got.ReconcileState)
	assert.Equal(t, "dex", got.Source)
	assert.Equal(t, []string{"authorization"}, got.ObservedAuth)
	assert.Equal(t, ReconcileObservedOnly, states["/pb.api.v1.RideService/New"].ReconcileState)
	assert.Equal(t, 1, res.Reconciliation.Confirmed)
	assert.Equal(t, 1, res.Reconciliation.ObservedOnly)
	assert.Equal(t, 1, res.Reconciliation.StaticOnly)
}
