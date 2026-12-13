package buddy

import _ "embed"

//go:embed templates/orchestrator-AGENTS.md
var OrchestratorAgentsMD []byte

//go:embed templates/hooks.json
var HooksJSONTemplate []byte

//go:embed skills/buddy/SKILL.md
var SkillMD []byte

//go:embed bin/buddy
var BuddyLauncherScript []byte

//go:embed skills/buddy-config/SKILL.md
var ConfigSkillMD []byte
