package executor

import (
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/translator/filesoverride"
)

func init() { filesoverride.Install() }
