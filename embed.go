package main

import (
	"embed"
	"io/fs"
)

//go:embed skills/convene/SKILL.md skills/convene/PROTOCOL.md
var embeddedSkillFiles embed.FS

func skillFS() (fs.FS, error) {
	return fs.Sub(embeddedSkillFiles, "skills/convene")
}
