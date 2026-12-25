//go:build windows

package server

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/platform"
)

func getSystem32Exe(name string) string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	candidate := filepath.Join(sysRoot, "System32", name)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return name
}

func (pe *PreflightEngine) fixLoopbackExemption(report *models.JoinHealthReport, isAdmin bool) {
	cni := getSystem32Exe("CheckNetIsolation.exe")

	var wg sync.WaitGroup
	var err1, err2, err3 error

	wg.Add(3)
	go func() {
		defer wg.Done()
		cmd1 := exec.Command(cni, "LoopbackExempt", "-a", "-n=Microsoft.MinecraftUWP_8wekyb3d8bbwe")
		platform.SetHidden(cmd1, true)
		err1 = cmd1.Run()
	}()

	go func() {
		defer wg.Done()
		cmd2 := exec.Command(cni, "LoopbackExempt", "-a", "-p=S-1-15-2-1958404141-86561845-1752920682-3514627264-3686427144-123375016-47567913")
		platform.SetHidden(cmd2, true)
		err2 = cmd2.Run()
	}()

	go func() {
		defer wg.Done()
		cmd3 := exec.Command(cni, "LoopbackExempt", "-a", "-n=Microsoft.MinecraftWindowsBeta_8wekyb3d8bbwe")
		platform.SetHidden(cmd3, true)
		err3 = cmd3.Run()
	}()

	wg.Wait()

	if err1 == nil || err2 == nil || err3 == nil {
		report.LoopbackFixed = true
		report.FixedIssues = append(report.FixedIssues, "Granted Windows UWP Loopback Exemption for Minecraft and Minecraft Preview clients (enables joining local servers on the same PC).")
	} else if !isAdmin {
		report.Warnings = append(report.Warnings, "Could not automatically grant Windows UWP Loopback Exemption (requires Administrator). If connecting to the server from the same PC, please launch LLSM as Administrator.")
	}
}

func (pe *PreflightEngine) configureFirewallRules(serverPath string, p4, p6 int, report *models.JoinHealthReport, isAdmin bool) {
	netsh := getSystem32Exe("netsh.exe")

	if !isAdmin {
		report.Warnings = append(report.Warnings, "Manager is not running with Administrator privileges. Windows Firewall rules could not be configured automatically. If external players cannot connect, run LLSM as Administrator or allow port 19132 UDP in Windows Defender Firewall.")
		return
	}

	cleanRule := func(name string) {
		delCmd := exec.Command(netsh, "advfirewall", "firewall", "delete", "rule", fmt.Sprintf("name=%s", name))
		platform.SetHidden(delCmd, true)
		_ = delCmd.Run()
	}

	var cleanWg sync.WaitGroup
	rulesToClean := []string{
		"LeviLamina BDS UDP Ports",
		"LeviLamina Server Mod Executable",
		"LeviLamina Vanilla BDS Executable",
	}
	cleanWg.Add(len(rulesToClean))
	for _, ruleName := range rulesToClean {
		go func(r string) {
			defer cleanWg.Done()
			cleanRule(r)
		}(ruleName)
	}
	cleanWg.Wait()

	var addWg sync.WaitGroup

	portsArg := fmt.Sprintf("%d,%d", p4, p6)
	addWg.Add(1)
	go func() {
		defer addWg.Done()
		fwPorts := exec.Command(netsh, "advfirewall", "firewall", "add", "rule",
			"name=LeviLamina BDS UDP Ports",
			"dir=in",
			"action=allow",
			"protocol=UDP",
			fmt.Sprintf("localport=%s", portsArg),
			"profile=private,domain",
		)
		platform.SetHidden(fwPorts, true)
		if err := fwPorts.Run(); err == nil {
			report.FirewallRulesAdded = true
			report.FixedIssues = append(report.FixedIssues, fmt.Sprintf("Configured Windows Defender Firewall inbound rule (Private/Domain) for UDP ports %d & %d.", p4, p6))
		} else {
			report.Warnings = append(report.Warnings, fmt.Sprintf("ERR_FIREWALL_BLOCKED: Failed to register firewall rule for UDP ports %d & %d: %v", p4, p6, err))
		}
	}()

	modExe := filepath.Join(serverPath, "bedrock_server_mod.exe")
	if _, err := os.Stat(modExe); err == nil {
		addWg.Add(1)
		go func() {
			defer addWg.Done()
			fwMod := exec.Command(netsh, "advfirewall", "firewall", "add", "rule",
				"name=LeviLamina Server Mod Executable",
				"dir=in",
				"action=allow",
				fmt.Sprintf("program=%s", modExe),
				"enable=yes",
				"profile=private,domain",
			)
			platform.SetHidden(fwMod, true)
			_ = fwMod.Run()
		}()
	}

	bdsExe := filepath.Join(serverPath, "bedrock_server.exe")
	if _, err := os.Stat(bdsExe); err == nil {
		addWg.Add(1)
		go func() {
			defer addWg.Done()
			fwBds := exec.Command(netsh, "advfirewall", "firewall", "add", "rule",
				"name=LeviLamina Vanilla BDS Executable",
				"dir=in",
				"action=allow",
				fmt.Sprintf("program=%s", bdsExe),
				"enable=yes",
				"profile=private,domain",
			)
			platform.SetHidden(fwBds, true)
			_ = fwBds.Run()
		}()
	}

	addWg.Wait()
}
