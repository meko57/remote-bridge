// Package skill embeds the Claude skill that teaches an agent how to use the VdsBridge tools,
// so that `vdsctl skill install` can copy it without a separate download.
package skill

import _ "embed"

// Name is the skill's folder name under ~/.claude/skills.
const Name = "vds-bridge"

//go:embed vds-bridge/SKILL.md
var SkillMD []byte
