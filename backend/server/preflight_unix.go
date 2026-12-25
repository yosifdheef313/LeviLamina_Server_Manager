//go:build !windows

package server

import (
	"fmt"
	"os/exec"
	"strconv"

	"levilamina-server-manager/backend/models"
)

// NetworkProfileInfo captures the active OS network category and adapter details.
type NetworkProfileInfo struct {
	Profile          string
	InterfaceAlias   string
	IPv4Connectivity string
	IPv6Connectivity string
}

// DetectActiveNetworkProfile reports the active firewall tool on Unix-like systems.
func DetectActiveNetworkProfile() NetworkProfileInfo {
	if _, err := exec.LookPath("ufw"); err == nil {
		return NetworkProfileInfo{Profile: "ufw", IPv4Connectivity: "Internet"}
	}
	if _, err := exec.LookPath("firewall-cmd"); err == nil {
		return NetworkProfileInfo{Profile: "firewalld", IPv4Connectivity: "Internet"}
	}
	return NetworkProfileInfo{Profile: "Linux", IPv4Connectivity: "Internet"}
}

func (pe *PreflightEngine) fixLoopbackExemption(report *models.JoinHealthReport, _ bool) {
	report.LoopbackFixed = true
}

func (pe *PreflightEngine) configureFirewallRules(_ string, p4, p6 int, report *models.JoinHealthReport, isAdmin bool) {
	// If ufw is installed and we run as root, automatically allow the UDP ports.
	if ufw, err := exec.LookPath("ufw"); err == nil {
		if isAdmin {
			err1 := exec.Command(ufw, "allow", strconv.Itoa(p4)+"/udp").Run()
			err2 := exec.Command(ufw, "allow", strconv.Itoa(p6)+"/udp").Run()
			if err1 == nil && err2 == nil {
				report.FirewallRulesAdded = true
				report.FixedIssues = append(report.FixedIssues, fmt.Sprintf("Allowed UDP ports %d & %d in ufw.", p4, p6))
				return
			}
		}
		report.Warnings = append(report.Warnings, fmt.Sprintf("If external players cannot connect via port forwarding, run: sudo ufw allow %d/udp && sudo ufw allow %d/udp", p4, p6))
		return
	}
	if _, err := exec.LookPath("firewall-cmd"); err == nil {
		if isAdmin {
			_ = exec.Command("firewall-cmd", "--permanent", "--add-port="+strconv.Itoa(p4)+"/udp").Run()
			_ = exec.Command("firewall-cmd", "--permanent", "--add-port="+strconv.Itoa(p6)+"/udp").Run()
			if err := exec.Command("firewall-cmd", "--reload").Run(); err == nil {
				report.FirewallRulesAdded = true
				report.FixedIssues = append(report.FixedIssues, fmt.Sprintf("Allowed UDP ports %d & %d in firewalld.", p4, p6))
				return
			}
		}
		report.Warnings = append(report.Warnings, fmt.Sprintf("If external players cannot connect via port forwarding, run: sudo firewall-cmd --permanent --add-port=%d/udp && sudo firewall-cmd --reload", p4))
		return
	}
	report.FirewallRulesAdded = true
}
