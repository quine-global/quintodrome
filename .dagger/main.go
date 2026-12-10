// Part of Quine Linux. See GUIDELINES.md in the quine-linux repo for conventions.
package main

import (
	"context"
	"strings"

	"dagger/quintodrome/internal/dagger"
)

type Quintodrome struct{}

// Ci runs the full Linux CI: lint, build, and test for both Go and JS.
func (m *Quintodrome) Ci(ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
) error {
	if err := m.LintGo(ctx, src); err != nil {
		return err
	}
	if err := m.FmtGo(ctx, src); err != nil {
		return err
	}
	if err := m.BuildGo(ctx, src); err != nil {
		return err
	}
	if err := m.TestGo(ctx, src); err != nil {
		return err
	}
	if err := m.LintJS(ctx, src); err != nil {
		return err
	}
	if err := m.BuildJS(ctx, src); err != nil {
		return err
	}
	if err := m.TestJS(ctx, src); err != nil {
		return err
	}
	return nil
}

// LintGo runs golangci-lint with the repo's .golangci.yml.
func (m *Quintodrome) LintGo(ctx context.Context, src *dagger.Directory) error {
	_, err := goContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo").
		// Fetch the release tarball directly instead of the install script,
		// whose hardcoded SHA256 for v2.12.0 doesn't match the re-uploaded
		// release tarball.
		WithExec([]string{"sh", "-c", "curl -sSfL https://github.com/golangci/golangci-lint/releases/download/v2.12.0/golangci-lint-2.12.0-linux-amd64.tar.gz | tar -xz --strip-components=1 -C /usr/local/bin"}).
		WithExec([]string{"golangci-lint", "run", "--timeout", "2m"}).
		Sync(ctx)
	return err
}

// FmtGo checks that goimports and go mod tidy leave the tree clean.
func (m *Quintodrome) FmtGo(ctx context.Context, src *dagger.Directory) error {
	_, err := goContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo").
		WithExec([]string{"sh", "-c", `
go run golang.org/x/tools/cmd/goimports@latest -w $(find . -name '*.go' | grep -v '_gen.go$' | grep -v '.pb.go$')
go mod tidy
test -z "$(git status --porcelain)"
`}).
		Sync(ctx)
	return err
}

// BuildGo compiles the Navidrome server and all packages.
func (m *Quintodrome) BuildGo(ctx context.Context, src *dagger.Directory) error {
	_, err := goContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo").
		WithExec([]string{"go", "build", "-tags", "netgo,sqlite_fts5", "./..."}).
		Sync(ctx)
	return err
}

// TestGo runs the Go test suite.
func (m *Quintodrome) TestGo(ctx context.Context, src *dagger.Directory) error {
	_, err := goContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo").
		WithExec([]string{"go", "test", "-tags", "netgo,sqlite_fts5", "./..."}).
		Sync(ctx)
	return err
}

// LintJS runs prettier and eslint in the web UI.
func (m *Quintodrome) LintJS(ctx context.Context, src *dagger.Directory) error {
	_, err := jsContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo/ui").
		WithExec([]string{"npm", "ci", "--ignore-scripts"}).
		WithExec([]string{"npm", "run", "check-formatting"}).
		WithExec([]string{"npm", "run", "lint"}).
		Sync(ctx)
	return err
}

// BuildJS builds the Navidrome web UI.
func (m *Quintodrome) BuildJS(ctx context.Context, src *dagger.Directory) error {
	_, err := jsContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo/ui").
		WithExec([]string{"npm", "ci", "--ignore-scripts"}).
		WithExec([]string{"npm", "run", "build"}).
		Sync(ctx)
	return err
}

// TestJS runs the JS test suite.
func (m *Quintodrome) TestJS(ctx context.Context, src *dagger.Directory) error {
	_, err := jsContainer().
		WithDirectory("/repo", src).
		WithWorkdir("/repo/ui").
		WithExec([]string{"npm", "ci", "--ignore-scripts"}).
		WithExec([]string{"npm", "test"}).
		Sync(ctx)
	return err
}

func goContainer() *dagger.Container {
	return dag.Container().
		From("golang:1.26").
		WithExec([]string{"apt-get", "update"}).
		WithExec([]string{"apt-get", "install", "-y", "zip"})
}

func jsContainer() *dagger.Container {
	return dag.Container().From("node:24")
}

// BuildDesktopWindows cross-compiles the Windows desktop app from a Linux
// container — no Windows host or Windows container needed. Per
// quine-linux/GUIDELINES.md §5, this replaces an earlier attempt that tried
// to run an actual Windows container (BuildKit's Windows container support
// requires the Dagger engine itself to run on a Windows host, which this
// repo's CI doesn't have — that approach was never wired up and never ran).
//
// The Navidrome sidecar (cgo is needed for the sqlite_fts5 tag) cross-compiles
// via a mingw-w64 CC; the Tauri/Rust shell cross-compiles via cargo-xwin
// against the MSVC target, which Tauri supports directly
// (https://v2.tauri.app/distribute/windows-installer/). Only the NSIS
// installer is produced, not the WiX MSI: Tauri's WiX step shells out to
// Windows PE tools (candle.exe/light.exe) that cargo-xwin has no path to run
// on Linux. tauri-winres, which embeds the icon/version info into the .exe,
// also needs `llvm-rc` (LLVM's resource compiler, its cross-compile stand-in
// for Windows' own rc.exe) on PATH — Debian's plain `llvm` package provides
// an unversioned /usr/bin/llvm-rc symlink, no extra setup needed.
//
// Unverified end-to-end — cross-compiled GUI/Tauri bundling is inherently
// harder to validate without a Windows host to run the result on. Review
// the exported bundle (and ideally smoke-test it on a real Windows machine)
// before relying on this for an actual release.
func (m *Quintodrome) BuildDesktopWindows(ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
) (*dagger.Directory, error) {
	const target = "x86_64-pc-windows-msvc"

	// Read desktop/rust-toolchain.toml's pinned channel via a standalone
	// Stdout() call, rather than inline in the main build chain. The `src`
	// argument above is mounted with noCache (it's the live host directory),
	// which taints every container step chained after a WithDirectory(src)
	// with the same no-cache behavior. The toolchain/cargo-xwin install
	// below is a multi-minute step that has nothing to do with the source
	// tree's contents, so it must be built *before* src is mounted to stay
	// cacheable across runs — reading the channel this way lets that happen
	// while still tracking the file instead of hardcoding its value.
	channelOut, err := dag.Container().From("node:24").
		WithDirectory("/repo", src).
		WithWorkdir("/repo").
		WithExec([]string{"sh", "-c", `grep channel desktop/rust-toolchain.toml | sed -E 's/.*"(.*)".*/\1/'`}).
		Stdout(ctx)
	if err != nil {
		return nil, err
	}
	rustChannel := strings.TrimSpace(channelOut)

	// Toolchain setup has no dependency on `src` from here down, so it's a
	// normal cacheable Dagger layer: apt packages, Go, and a pinned Rust
	// toolchain + cargo-xwin stay cached across runs instead of reinstalling
	// (including a multi-minute `cargo install cargo-xwin` compile) on
	// every single invocation.
	ctr := dag.Container().
		From("node:24").
		WithExec([]string{"sh", "-c", `set -e
apt-get update
apt-get install -y --no-install-recommends \
  curl ca-certificates git build-essential pkg-config \
  gcc-mingw-w64-x86-64 nsis clang lld llvm
rm -rf /var/lib/apt/lists/*
`}).
		WithExec([]string{"sh", "-c", "curl -fsSL https://go.dev/dl/go1.26.0.linux-amd64.tar.gz | tar -C /usr/local -xz"}).
		WithEnvVariable("HOME", "/root").
		WithEnvVariable("RUSTUP_HOME", "/root/.rustup").
		WithEnvVariable("CARGO_HOME", "/root/.cargo").
		WithEnvVariable("PATH", "/root/.cargo/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin").
		// Install rustup with no default toolchain, then install and pin the
		// exact channel desktop/rust-toolchain.toml specifies. This matters
		// because the Tauri build below runs from inside desktop/, where
		// rustup auto-selects that toolchain-file channel rather than
		// whatever default toolchain was installed — installing only a
		// "stable" toolchain and adding the target to *that* (an earlier
		// version of this function did exactly that) leaves the actual
		// channel used without the target, and cargo-xwin fails with
		// "Target ... is not installed" despite rustup reporting it
		// installed for the (wrong, unused) stable toolchain.
		WithExec([]string{"sh", "-c", "curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --default-toolchain none"}).
		WithExec([]string{"rustup", "toolchain", "install", rustChannel, "--target", target}).
		WithExec([]string{"rustup", "default", rustChannel}).
		WithExec([]string{"cargo", "install", "--locked", "cargo-xwin"})

	ctr = ctr.
		WithDirectory("/repo", src).
		WithWorkdir("/repo/ui").
		WithExec([]string{"npm", "ci", "--ignore-scripts"}).
		WithExec([]string{"npm", "run", "build"}).
		WithWorkdir("/repo").
		// Scoped to this one command (via sh -c) rather than WithEnvVariable,
		// so CC/GOOS/GOARCH don't leak into the later cargo-xwin/npx build.
		WithExec([]string{"sh", "-c", "CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc go build -tags netgo,sqlite_fts5 -o navidrome.exe"}).
		WithExec([]string{"mkdir", "-p", "desktop/src-tauri/binaries"}).
		WithExec([]string{"cp", "navidrome.exe", "desktop/src-tauri/binaries/navidrome-" + target + ".exe"})

	built := ctr.
		WithWorkdir("/repo/desktop").
		WithExec([]string{
			// Pinned to 2.11.5, not the floating "@2": the 2.12.x CLI's
			// bundled NSIS template references a Win\RestartManager.nsh
			// macro that the nsis_tauri_utils v0.5.3 plugin pack it
			// downloads doesn't provide (an upstream tauri-apps/tauri
			// regression), which fails `makensis` with "could not find
			// Win\RestartManager.nsh". This only affects the NSIS/Windows
			// leg, not the native macOS build elsewhere in desktop.yml
			// (macOS packaging doesn't go through NSIS).
			"npx", "--yes", "@tauri-apps/cli@2.11.5", "build",
			"--runner", "cargo-xwin",
			"--target", target,
			"--bundles", "nsis",
		})

	return built.Directory("/repo/desktop/src-tauri/target/" + target + "/release/bundle/nsis"), nil
}
