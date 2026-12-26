package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/proto"
)

func main() {
	modeFlag := flag.String("mode", "", "starting mode: plan, ask, edits or auto (default: [session] mode in config.toml, else plan)")
	cfgFlag := flag.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := flag.String("workspace", "", "workspace directory (default: enclosing git root or current directory)")
	stateDirFlag := flag.String("state-dir", "", "override daemon state directory (for tack daemon --fake)")
	attachFlag := flag.String("session", "", "attach directly to an existing session ID")
	tackBinFlag := flag.String("tack-bin", "", "path to tack/tackd binary for auto-spawning the daemon")
	noSpawnFlag := flag.Bool("no-spawn", false, "do not auto-spawn tack daemon if none is running")
	skinFlag := flag.String("skin", "australis", "FluidUI look: australis or borealis")
	stressFlag := flag.Int("stress", 0, "render synthetic N-block transcript for performance benchmarking")
	tailFlag := flag.Int("mount-tail", DefaultMountTail, "initial number of trailing blocks mounted in MessageScroller")
	inactiveFlag := flag.Bool("inactive", false, "open window without stealing focus")
	winX := flag.Int("x", -1, "initial window X")
	winY := flag.Int("y", -1, "initial window Y")
	flag.Parse()

	if *modeFlag != "" && !config.ValidMode(*modeFlag) {
		fmt.Fprintf(os.Stderr, "tack-desktop: -mode %q is not a mode (plan, ask, edits or auto)\n", *modeFlag)
		os.Exit(2)
	}

	dialOpts := DialOptions{
		ConfigPath: *cfgFlag,
		StateDir:   *stateDirFlag,
		TackBinary: *tackBinFlag,
		NoSpawn:    *noSpawnFlag,
	}
	env, err := ResolveEnv(dialOpts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tack-desktop:", err)
		os.Exit(1)
	}
	ws, err := ClientWorkspace(*wsFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tack-desktop:", err)
		os.Exit(1)
	}

	app, err := NewDesktopApp(AppConfig{
		Env:          env,
		DialOpts:     dialOpts,
		Workspace:    ws,
		InitialMode:  proto.Mode(*modeFlag),
		AttachID:     proto.SessionID(*attachFlag),
		Skin:         *skinFlag,
		StressBlocks: *stressFlag,
		MountTail:    *tailFlag,
		ShowInactive: *inactiveFlag,
		WinX:         *winX,
		WinY:         *winY,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "tack-desktop:", err)
		os.Exit(1)
	}
	if err := app.Run(*inactiveFlag, *winX, *winY); err != nil {
		fmt.Fprintln(os.Stderr, "tack-desktop:", err)
		os.Exit(1)
	}
}
