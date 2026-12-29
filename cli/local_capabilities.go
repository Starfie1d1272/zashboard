package main

// Local inventory uses the existing help registry (the installed build's
// command interface), not inferred Controller capabilities or another leaf list.
func (a *application) localCapabilities() result {
	const op = "capabilities"
	if a.profileID != "" {
		return invalid(op, "--local does not select a Controller profile")
	}
	commands := make(map[string]string, len(help))
	for domain := range help {
		commands[domain], _ = commandHelp(domain)
	}
	history := make(map[string]string, len(historyCommandHelp)+1)
	for command, usage := range historyCommandHelp {
		history[command] = usage
	}
	history["service"] = historyInstallHelp + "\n" + recorderServiceHelp
	data := map[string]any{
		"scope":                  "local",
		"discovery":              "built-in-help",
		"build":                  releaseInfo(),
		"commands":               commands,
		"historyCommands":        history,
		"controllerCapabilities": "unprobed",
		"embeddedUI":             localEdition() == "full",
	}
	return verified(op, "", data, rootHelp+"\n"+editionHelp())
}
