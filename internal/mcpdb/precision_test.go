package mcpdb

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedPrecisionBootstrapPreservesIntegersWithoutChangingDecimals(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node required for MCP runtime")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src/config"), 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"type":"module"}`), 0600)
	_ = os.WriteFile(filepath.Join(root, "src/config/index.js"), []byte(`export const mcpConfig={mysql:{acquireTimeout:1,timeout:1}};`), 0600)
	entry := filepath.Join(root, "index.js")
	_ = os.WriteFile(entry, []byte(`import {mcpConfig} from './src/config/index.js';const cast=raw=>mcpConfig.mysql.typeCast({type:'LONGLONG',string:()=>raw},()=>{throw Error('fallback')});if('timeout' in mcpConfig.mysql||'acquireTimeout' in mcpConfig.mysql)throw Error('ignored options');console.log(JSON.stringify({id:cast('9007199254745770'),small:cast('42'),missing:cast(null),decimal:mcpConfig.mysql.typeCast({type:'NEWDECIMAL'},()=>'1.20')}));`), 0600)
	command := exec.Command(node, "--import", "data:text/javascript;base64,"+base64.StdEncoding.EncodeToString([]byte(precisionBootstrap)), entry)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("precision bootstrap failed: %v %s", err, output)
	}
	if strings.TrimSpace(string(output)) != `{"id":9007199254745770,"small":42,"missing":null,"decimal":"1.20"}` {
		t.Fatal("integer precision/type changed", string(output))
	}
}
