// Command forbidden-plugin is a fixture of scripts/test-check-pluginsdk.sh:
// its tests import root packages other than the SDK, behind build
// constraints, which check-pluginsdk.sh must still refuse.
package main

func main() {}
