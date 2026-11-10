// Package setup wires Dota up to the app: it finds the Dota 2 install through Steam and writes the
// Game State Integration cfg that makes Dota post game state to the GSI receiver at 10 Hz, carrying
// the auth token the receiver checks. When Dota can't be found it hands back what the user needs to
// place the cfg by hand.
//
// The cfg has its own name, so this app and an installed 0.1.x each keep their cfg in the same
// gamestate_integration folder and Dota feeds both. The 0.1.x file is never read, rewritten or removed.
package setup

import (
	"log/slog"
	"sync"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// LaunchOption is the Steam launch option the setup screen shows. Dota only loads gamestate_integration
// cfgs when started with it.
const LaunchOption = "-gamestateintegration"

// Options configures an Installer.
type Options struct {
	Settings *settings.Store
	// GSIPort is the loopback port the cfg points Dota at: appinfo.GSIPort.
	GSIPort int
	// Registry reads the Steam install path. Nil skips the registry, leaving only ProgramFilesX86.
	Registry Registry
	// ProgramFilesX86 is %ProgramFiles(x86)%, whose Steam folder is the last place looked. Blank skips it.
	ProgramFilesX86 string
	Logger          *slog.Logger
}

// Installer discovers Dota and installs the GSI cfg into it.
type Installer struct {
	settings        *settings.Store
	port            int
	registry        Registry
	programFilesX86 string
	log             *slog.Logger

	// mu makes mint, cfg write and persist one step. Two racing first installs would otherwise each
	// mint a token, the last cfg write winning on disk and the first persist winning in settings, and
	// the receiver would then drop every frame.
	mu sync.Mutex
}

// New returns an Installer.
func New(opts Options) *Installer {
	return &Installer{
		settings:        opts.Settings,
		port:            opts.GSIPort,
		registry:        opts.Registry,
		programFilesX86: opts.ProgramFilesX86,
		log:             opts.Logger,
	}
}

// DiscoverResult says whether a Dota install was found and where.
type DiscoverResult struct {
	Found   bool    `json:"found"`
	DotaDir *string `json:"dotaDir"`
}

// InstallResult is the outcome of an automatic install. Installed false with null paths means Dota
// could not be found.
type InstallResult struct {
	Installed bool    `json:"installed"`
	DotaDir   *string `json:"dotaDir"`
	CfgPath   *string `json:"cfgPath"`
}

// ManualInstructions is what the user needs to place the cfg by hand. TargetDir is null when Dota
// could not be found.
type ManualInstructions struct {
	CfgFileName string  `json:"cfgFileName"`
	CfgBody     string  `json:"cfgBody"`
	TargetDir   *string `json:"targetDir"`
}

// Discover locates the Dota install.
func (i *Installer) Discover() DiscoverResult {
	dir, ok := i.FindDotaInstallDir()
	if !ok {
		return DiscoverResult{}
	}
	return DiscoverResult{Found: true, DotaDir: &dir}
}
