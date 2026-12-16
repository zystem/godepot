package settings_test

import (
	"go.yaml.in/yaml/v3"

	"github.com/zystem/godepot/internal/settings"
)

func yamlOut(u *settings.Users) ([]byte, error) { return yaml.Marshal(u) }
