package guard

import (
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// want: "" silent, "write" an ask naming a write, "ask" an ask because a
// write cannot be ruled out (expansion, code runner, parse failure).
var cases = []struct {
	cmd, want, reason string // reason: substring of the reason, optional
}{
	// Rule 3: writes.
	{`xcli post hi --yes`, "write", "`xcli post … --yes` would publish to X"},
	{`xcli post "--yes"`, "write", ""},
	{`xcli post '--yes' hi`, "write", ""},
	{`xcli post \--yes hi`, "write", ""},
	{`xcli post $'--yes' hi`, "write", ""},
	{`xcli post $'\x2d-yes' hi`, "write", ""},
	{`xcli post $"--yes" hi`, "write", ""},
	{`xcli post '$X' --yes`, "write", ""},
	{`xcli post hi --yes=true`, "write", ""},
	{`xcli post hi --yes=1`, "write", ""},
	{`xcli post hi --yes=T`, "write", ""},
	{`xcli post hi --yes=maybe`, "write", ""},
	{`xcli --json post --yes hi`, "write", "`xcli post … --yes`"},
	{`xcli --auth oauth1 delete 123 --yes`, "write", "delete a post on X"},
	{`xcli --yes --auth=oauth2 bookmark 1`, "write", "change your bookmarks"},
	{`xcli thread --from-file t.txt --yes`, "write", "publish to X"},
	{`xcli upload cat.png --yes`, "write", "upload media"},
	{`xcli dm send @x hi --yes`, "write", "`xcli dm send … --yes` would send a direct message"},
	{`xcli follow @x --yes`, "write", "follow a user on X"},
	{`xcli call createPosts --set text=hi --yes`, "write", "`xcli call createPosts … --yes`"},
	{`xcli api POST /2/tweets --set text=hi --yes`, "write", "`xcli api POST … --yes`"},
	{`xcli posts create-posts --body '{"text":"hi"}' --yes`, "write", "`xcli posts create-posts … --yes`"},
	{`xcli auth logout --all --yes`, "write", "remove stored X credentials"},
	// Review fixes: -- is not the end of flags when a flag takes it as a value.
	{`xcli api POST /2/tweets --set text=hi --output -- --yes`, "write", "`xcli api POST … --yes`"},
	// Names decoded or built at run time.
	{`$'\x78cli' post hi --yes`, "write", ""},
	{`xcl$'\151' post hi --yes`, "write", ""},
	{`$'\u0078cli' post hi --yes`, "write", ""},
	{`x${z}cli post hi --yes`, "ask", "built at run time"},
	{`x$(true)cli post hi --yes`, "ask", "built at run time"},
	{`xcl$I post hi --yes`, "ask", "built at run time"},
	{`/usr/bin/x"$E"cli post hi --yes`, "ask", "built at run time"},
	{`./xc?i post hi --yes`, "write", ""},
	{`x${z}cli read 1`, "", ""},
	{`$CMD post hi --yes`, "", ""},
	{`$X$Y post hi --yes`, "", ""},
	{`${X}cli post hi --yes`, "ask", "built at run time"},
	{`${X}li post hi --yes`, "", ""},
	{` <()li<()`, "", ""},
	{`<(true)xcli post --yes`, "ask", ""},
	{`busybox sh -c 'xcli post hi --yes'`, "write", ""},
	{`toybox sh -c 'xcli post hi --yes'`, "write", ""},
	{`echo 'xcli post hi --yes' | busybox ash`, "ask", "on stdin"},
	// Local changes without --yes.
	{`xcli api GET /2/users/me --output me.json`, "write", "write or overwrite a local file"},
	{`xcli api GET /2/users/me --output=me.json`, "write", "local file"},
	{`xcli media get-media --output "$F"`, "write", "local file"},
	{`xcli api GET /2/users/me --output -`, "", ""},
	{`xcli api GET /2/users/me --output=-`, "", ""},
	{`xcli auth setup`, "write", "change xcli's stored X credentials"},
	{`xcli auth login --for bookmarks`, "write", "sign in"},
	{`xcli auth bearer --token-stdin < t`, "write", "token endpoint"},
	{`xcli auth logout --oauth1`, "write", "remove stored X credentials"},
	{`xcli spec update`, "write", "replace xcli's local copy"},
	{`xcli auth status`, "", ""},
	{`xcli auth check createPosts --yes`, "", ""},
	{`xcli auth scopes`, "", ""},
	{`xcli spec version`, "", ""},
	{`xcli spec diff ./new.json`, "", ""},
	// Read-only commands stay silent whatever their arguments.
	{`xcli search "$QUERY" --limit 5`, "", ""},
	{`xcli read "$ID"`, "", ""},
	{`xcli version --yes`, "", ""},
	{`for id in $(cat ids); do xcli read "$id"; done`, "", ""},
	{`xcli dm list --with "$U"`, "", ""},
	{`xcli bookmarks --new --peek`, "", ""},
	{`xcli ops --search "$Q"`, "", ""},
	{`xcli $CMD hi`, "ask", ""},
	{`xcli "$SUB" list`, "ask", ""},
	{`xcli --auth $A read 1`, "ask", ""},
	{`xcli dm $SUB @x hi`, "ask", ""},
	// Runners whose inner command is static are classified, not asked.
	{`bash -c 'cd /Users/x/code/xcli && make test'`, "", ""},
	{`ssh server 'ls /opt/xcli'`, "", ""},
	{`watch -n5 xcli bookmarks --new --peek`, "", ""},
	{`ls f | xargs grep -l xcli`, "", ""},
	{`find . -name '*.md' -exec grep -l xcli {} \;`, "", ""},
	{`xcli post hi --yes --dry-run`, "write", ""},
	{`xcli post secret-looking-text --yes`, "write", "`xcli post … --yes`"},
	{`/usr/local/bin/xcli post hi --yes`, "write", ""},
	{`./bin/xcli post hi --yes`, "write", ""},
	{`~/go/bin/xcli post hi --yes`, "write", ""},
	{`"$HOME/go/bin/xcli" post hi --yes`, "write", ""},
	{`\xcli post hi --yes`, "write", ""},
	{`XCLI post hi --yes`, "write", ""},
	{`x""cli post hi --yes`, "write", ""},
	{`x'c'li post hi --yes`, "write", ""},
	{`xc\li post hi --yes`, "write", ""},
	{`$'xcli' post hi --yes`, "write", ""},
	{`FOO=1 BAR=2 xcli post hi --yes`, "write", ""},
	{`command xcli post hi --yes`, "write", ""},
	{`builtin xcli post hi --yes`, "write", ""},
	{`exec -a name xcli post hi --yes`, "write", ""},
	{`env -i A=1 -u B xcli post hi --yes`, "write", ""},
	{`nohup xcli post hi --yes &`, "write", ""},
	{`time -p xcli post hi --yes`, "write", ""},
	{`timeout -s KILL 30s xcli post hi --yes`, "write", ""},
	{`nice -n 5 xcli post hi --yes`, "write", ""},
	{`stdbuf -oL xcli post hi --yes`, "write", ""},
	{`noglob xcli post hi --yes`, "write", ""},
	{`sudo -u me -E xcli post hi --yes`, "write", ""},
	{`sudo -u me env A=1 timeout 5 /usr/local/bin/xcli --json follow @x --yes`, "write", ""},
	// Compound commands: one part writes.
	{`xcli read 1 && xcli like 1 --yes`, "write", "like a post"},
	{`xcli read 1; xcli post hi --yes`, "write", ""},
	{`xcli read 1 || xcli post hi --yes`, "write", ""},
	{`xcli read 1 | xcli post hi --yes`, "write", ""},
	{`xcli read 1 |& xcli post hi --yes`, "write", ""},
	{"xcli read 1\nxcli post hi --yes", "write", ""},
	{`cd ~/code/xcli && ./xcli post hi --yes > out.json 2>&1`, "write", ""},
	{`xcli post hi --yes 2>/dev/null >>log`, "write", ""},
	// Nesting.
	{`echo "$(xcli post hi --yes)"`, "write", ""},
	{"echo `xcli post hi --yes`", "write", ""},
	{`(xcli post hi --yes)`, "write", ""},
	{`{ xcli post hi --yes; }`, "write", ""},
	{`if true; then xcli post hi --yes; fi`, "write", ""},
	{`while read -r l; do xcli read "$l"; done < ids; xcli post hi --yes`, "write", ""},
	{`case x in x) xcli post hi --yes;; esac`, "write", ""},
	{`diff <(xcli post hi --yes) b`, "write", ""},
	{`echo ${X:-$(xcli post hi --yes)}`, "write", ""},
	{"cat <<EOF\n$(xcli post hi --yes)\nEOF", "write", ""},
	{`f() { xcli post hi --yes; }`, "write", ""},
	{`caffeinate xcli post hi --yes`, "write", "`caffeinate` appears to run `xcli post … --yes`"},
	{`go run ./cmd/xcli post hi --yes`, "write", "`go` appears to run"},
	// Rule 4: cannot be ruled out.
	{`X=--yes; xcli post hi $X`, "ask", "shell expansion"},
	{`xcli post hi "$FLAGS"`, "ask", "shell expansion"},
	{`xcli post hi ${FLAGS}`, "ask", ""},
	{`xcli post hi $(cat flags)`, "ask", ""},
	{"xcli post hi `cat flags`", "ask", ""},
	{`xcli post hi --{yes,no}`, "ask", ""},
	{`xcli post hi --y*`, "ask", ""},
	{`xcli post hi *`, "ask", ""},
	{`for id in 1 2; do xcli like $id --yes; done`, "write", ""},
	{`for id in 1 2; do xcli like $id; done`, "ask", ""},
	{`xcli read "$URL"`, "", ""},
	{`eval "xcli post hi --yes"`, "write", ""},
	{`eval "$CMD" # xcli`, "ask", "eval"},
	{`bash -c 'xcli post hi --yes'`, "write", ""},
	{`CMD='xcli post'; bash -c "$CMD"`, "ask", "bash -c"},
	{`sh -ec 'xcli post hi'`, "", ""},
	{`zsh -lc "xcli whoami"`, "", ""},
	{`echo 'xcli post hi --yes' | sh`, "ask", "feeds a script to sh on stdin"},
	{"bash <<EOF\nxcli post hi --yes\nEOF", "ask", "on stdin"},
	{`bash -s < script-with-xcli.sh`, "ask", ""},
	{`echo 1 | xargs -I{} xcli like {} --yes`, "write", ""},
	{`echo 1 | xargs xcli like`, "ask", "xargs"},
	{`echo 1 | xargs xcli read`, "", ""},
	{`source ./xcli-env.sh`, "ask", "source"},
	{`. ./xcli-env.sh`, "ask", ""},
	{`find . -name '*.txt' -exec xcli post --from-file {} --yes \;`, "write", ""},
	{`find . -name '*.txt' -exec xcli post --from-file {} \;`, "ask", "find -exec"},
	{`find . -exec sh -c 'xcli post "$1" --yes' _ {} \;`, "write", ""},
	{`parallel xcli like ::: 1 2`, "ask", "parallel"},
	{`parallel xcli read ::: 1 2`, "", ""},
	{`python3 -c 'import os; os.system("xcli post hi --yes")'`, "ask", "python one-liner"},
	{`node -e 'require("child_process").execSync("xcli post hi --yes")'`, "ask", "node one-liner"},
	{`perl -e 'system("xcli post hi --yes")'`, "ask", ""},
	{`ruby -e 'system("xcli post hi --yes")'`, "ask", ""},
	{`echo 'import os; os.system("xcli post --yes")' | python3`, "ask", "on stdin"},
	{`env -S 'xcli post hi --yes'`, "write", ""},
	{`env -S "$X" # xcli`, "ask", "env -S"},
	{`sudo sh -c 'xcli post hi --yes'`, "write", ""},
	{`watch -n 60 xcli read 1`, "", ""},
	{`watch -n 60 xcli post hi --yes`, "write", ""},
	{`ssh box 'xcli post hi --yes'`, "write", ""},
	{`ssh -p 22 box xcli like 1 --yes`, "write", ""},
	{`ssh box "$REMOTE" # xcli`, "ask", "ssh"},
	{`awk 'BEGIN { system("xcli post hi --yes") }'`, "ask", "awk"},
	{`X=xcli; $X post hi --yes`, "ask", "name comes from a shell expansion"},
	{`xcli post "unterminated --yes`, "ask", "could not be parsed"},
	{`xcli post hi --yes )`, "write", ""},
	{`echo $(xcli read 1`, "ask", "could not be parsed"},
	// Re-check 2: unlisted wrappers followed by a shell, or with xcli text.
	{`caffeinate -i sh -c 'xcli post hi --yes'`, "write", ""},
	{`arch -arm64 zsh -c 'xcli post hi --yes'`, "write", ""},
	{`setsid bash -c 'xcli post hi --yes'`, "write", ""},
	{`unbuffer sh -c 'xcli post hi --yes'`, "write", ""},
	{`ionice -c3 sh -c 'xcli post hi --yes'`, "write", ""},
	{`chroot / sh -c 'xcli post hi --yes'`, "write", ""},
	{`chroot / busybox sh -c 'xcli post hi --yes'`, "write", ""},
	{`op run -- sh -c 'xcli post hi --yes'`, "write", ""},
	{`direnv exec . sh -c 'xcli post hi --yes'`, "write", ""},
	{`asdf exec sh -c 'xcli post hi --yes'`, "write", ""},
	{`npx -y sh -c 'xcli post hi --yes'`, "write", ""},
	{`xcrun sh -c 'xcli post hi --yes'`, "write", ""},
	{`docker exec c sh -c 'xcli post hi --yes'`, "write", ""},
	{`kubectl exec pod -- sh -c 'xcli post hi --yes'`, "write", ""},
	{`nsenter -t 1 /bin/sh -c 'xcli post hi --yes'`, "write", ""},
	{`docker exec c sh -c "$CMD" # xcli`, "ask", ""},
	{`docker exec c sh -c 'xcli read 1'`, "", ""},
	{`docker exec c bash -lc 'cd /srv/xcli && make'`, "", ""},
	{`somewrapper --cmd 'xcli post hi --yes'`, "write", ""},
	{`somewrapper --cmd 'xcli read 1'`, "", ""},
	{`gh pr create --body "xcli post --yes is gated"`, "", ""},
	{`git commit -m "fix: xcli post now needs --yes"`, "", ""},
	{`rg -n "xcli post .* --yes" docs`, "", ""},
	{`printf '%s\n' "xcli post hi --yes" | tee note.txt`, "", ""},
	{`jq -r '.cmd' <<< '{"cmd":"xcli post --yes"}'`, "", ""},
	{`curl -d 'xcli post hi --yes' https://example.com`, "", ""},
	{`sed -n '/xcli post --yes/p' README.md`, "", ""},
	{`alias p='xcli post hi --yes'`, "write", ""},
	{`open -a Terminal --args sh -c 'xcli post hi --yes'`, "write", ""},
	{`open README.md`, "", ""},
	{`git rebase -i HEAD~3 --exec 'xcli post hi --yes'`, "write", ""},
	{`git rebase --exec='xcli post hi --yes' main`, "write", ""},
	{`git -c alias.p='!xcli post hi --yes' p`, "write", ""},
	{`git -c core.pager='xcli post hi --yes' log`, "write", ""},
	{`git bisect run xcli post hi --yes`, "write", ""},
	{`git submodule foreach --recursive 'xcli post hi --yes'`, "write", ""},
	{`git commit -m 'xcli post hi --yes'`, "", ""},
	{`git -c user.name=$NAME commit -m 'fix xcli post'`, "", ""},
	{`git cherry-pick -x abc123`, "", ""},
	{`git rebase --exec 'make test' main`, "", ""},
	{`man -P 'xcli post hi --yes' ls`, "write", ""},
	{`man xcli`, "", ""},
	{`bat --pager='xcli post hi --yes' README.md`, "write", ""},
	{`rg --pre 'xcli post hi --yes' foo`, "write", ""},
	{`rg 'xcli post hi --yes' docs/`, "", ""},
	{`sort --compress-program='xcli post hi --yes' f`, "write", ""},
	{`open -a Terminal ~/code/xcli`, "", ""},
	{`xcli balance`, "", ""},
	{`xcli balance --yes $X`, "", ""},
	{`alias r='xcli read'`, "", ""},
	// The post cache commands: local only, never asked about.
	{`xcli cache stats`, "", ""},
	{`xcli cache stats --json`, "", ""},
	{`xcli cache clear`, "", ""},
	{`xcli cache clear --expired`, "", ""},
	{`xcli cache clear && xcli post hi --yes`, "write", "`xcli post … --yes` would publish to X"},
	// Globs and brackets in the command name: matched as a pattern.
	{`./[x]cli post hi --yes`, "write", ""},
	{`./xc[l]i post hi --yes`, "write", ""},
	{`bin/xc* post hi --yes`, "write", ""},
	{`./x*i post hi --yes`, "write", ""},
	{`./x* post hi --yes`, "write", ""},
	{`~/go/bin/xc* post hi`, "ask", "glob that may match xcli"},
	{`/usr/local/bin/x* post hi`, "ask", "glob that may match xcli"},
	{`./X* post hi --yes`, "write", ""},
	{`./x* read 1`, "", ""},
	{`./x*`, "ask", ""},
	{`./y* post hi --yes`, "", ""},
	{`./[ab]cli post hi --yes`, "", ""},
	// parallel templates and combined -c flags.
	{`parallel 'xcli like {} --yes' ::: 1 2`, "write", ""},
	{`parallel -j2 'xcli like {} --yes' ::: 1 2`, "write", ""},
	{`parallel --jobs 2 'xcli like {} --yes' ::: 1 2`, "write", ""},
	{`parallel 'xcli like {}' ::: 1 2`, "ask", ""},
	{`parallel 'xcli read {}' ::: 1 2`, "", ""},
	{`script -qc 'xcli post hi --yes' /dev/null`, "write", ""},
	{`su -lc 'xcli post hi --yes' me`, "write", ""},
	// Interpreter one-liners ask only when the code can run a command.
	{`python3 -c 'print("xcli")'`, "", ""},
	{`node -e 'console.log("xcli post --yes")'`, "", ""},
	{`python3 -c 'import subprocess; subprocess.run(["xcli","post","hi","--yes"])'`, "ask", "python one-liner"},
	{`ruby -e 'puts %x(xcli read 1)'`, "ask", ""},
	{`python3 -c 'import os,sys; os.system(sys.argv[1])' 'xcli post --yes'`, "ask", ""},
	// Code in a here-document that is the interpreter's only input is
	// classified: silent without anything that can run a command, else an
	// ask when xcli may be named (not as a cd/pushd/git -C argument or a
	// directory component followed by more path).
	{"cd /path/to/code/xcli && python3 - <<'PY'\nprint(1)\nPY", "", ""},
	{"cd /path/to/code/plugins-xcli && python3 - <<'PY'\nprint(1)\nPY", "", ""},
	{"cd /path/to/code/xcli && python3 - <<'PY'\nprint(\"xcli\")\nPY", "", ""},
	{"cd /code/xcli && python3 - <<'PY'\np = 'internal/x.go'\ns = open(p).read()\nopen(p, 'w').write(s.replace('a', 'b'))\nPY", "", ""},
	{"cd /code/xcli && python3 - <<'PY'\nimport re\ns = open('/code/xcli/internal/x.go').read()\nPY", "", ""},
	{"git -C /code/xcli status && python3 - <<'PY'\nimport json\nprint(1)\nPY", "", ""},
	{"pushd /code/xcli && python3 - <<'PY'\nimport json\nPY", "", ""},
	{"cd /code/xcli && python3 - <<PY\nimport re\nprint('\\$HOME')\nPY", "", ""},
	{"cd /code/xcli && node <<'JS'\nconsole.log(1)\nJS", "", ""},
	{"cd /code/xcli && sudo python3 - <<'PY'\nprint(1)\nPY", "", ""},
	{"cd /code/xcli && python3 - 0<<'PY'\nprint(1)\nPY", "", ""},
	{"cd /code/xcli && python3 - <<'PY'\nimport subprocess\nsubprocess.run([\"xcli\",\"post\",\"hi\",\"--yes\"])\nPY", "ask", "feeds code that can run commands to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'\nimport os\nos.system(\"./xcli post hi --yes\")\nPY", "ask", "can run commands"},
	{"T=xcli python3 - <<'PY'\nimport os, subprocess\nsubprocess.run([os.environ[\"T\"],\"post\",\"hi\",\"--yes\"])\nPY", "ask", "can run commands"},
	{"export T=xcli; python3 - <<'PY'\nimport os, subprocess\nsubprocess.run([os.environ[\"T\"],\"post\",\"hi\",\"--yes\"])\nPY", "ask", "can run commands"},
	{"T=$'\\x78cli' python3 - <<'PY'\nimport os, subprocess\nsubprocess.run([os.environ['T'],'post','hi','--yes'])\nPY", "ask", "can run commands"},
	{"T=/code/xcli/ python3 - <<'PY'\nimport os\nos.execv(os.environ['T'] + 'x', [])\nPY", "ask", "can run commands"},
	{"cd /code/xcli && python3 - <<'PY'\nimport subprocess\nsubprocess.run([\"./xcli\",\"post\",\"hi\",\"--yes\"])\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nimport subprocess\nsubprocess.run([\"/code/xcli/xcli\",\"post\",\"hi\",\"--yes\"])\nPY", "ask", "can run commands"},
	{"python3 - xcli <<'PY'\nimport subprocess, sys\nsubprocess.run([sys.argv[1], 'post'])\nPY", "ask", "can run commands"},
	{"cd $(dirname /code/xcli/xcli) && python3 - <<'PY'\nimport yaml\nPY", "ask", "can run commands"},
	{"cd /code/xcli && python3 - <<'PY'\nimport sh\nsh.xcli('post', 'hi', '--yes')\nPY", "ask", "can run commands"},
	{"cd /code/xcli && python3 - <<PY\nprint(\"$(date)\")\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<PY\nprint(\"$X\")\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<PY\nprint(`date`)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY' < other.py\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'A' <<'B'\nprint(1)\nA\nprint(2)\nB", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<< 'print(1)'", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - 3<<'PY'\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - {fd}<<'PY'\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && echo 'import os' | python3 - <<'PY'\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && echo x |\npython3 - <<'PY'\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && echo x | { python3 - <<'PY'\nprint(1)\nPY\n}", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'", "ask", "feeds code to python on stdin"},
	{"python3 - <<'PY' | sh\nprint(\"xcli post hi --yes\")\nPY", "ask", "feeds a script to sh on stdin"},
	{"cd /code/xcli && node - <<'JS'\nrequire(\"child_process\").execSync(\"xcli post hi --yes\")\nJS", "ask", "to node on stdin"},
	{"ruby - <<'RB'\nsystem(\"xcli\", \"post\", \"hi\", \"--yes\")\nRB", "ask", "to ruby on stdin"},
	{"ruby <<'RB'\nputs `xcli post hi --yes`\nRB", "ask", "to ruby on stdin"},
	{"perl - <<'PL'\nsystem(\"xcli post hi --yes\")\nPL", "ask", "to perl on stdin"},
	{"perl - <<'PL'\nprint qx(xcli post hi --yes)\nPL", "ask", "to perl on stdin"},
	{"perl - <<'PL'\nopen(my $f, \"|-\", \"xcli\", \"post\", \"hi\", \"--yes\")\nPL", "ask", "to perl on stdin"},
	{"python3 - <<'PY' && xcli post hi --yes\nprint(1)\nPY", "write", ""},
	{"python3 - <<'PY'\nprint(1)\nPY\nxcli post hi --yes", "write", ""},
	// Here-documents end where bash and zsh end them: "PL\r" is not the
	// delimiter, and in an unquoted body a backslash-newline joins the next
	// line first. A here-document opened inside $(..) with its body outside
	// is read differently by bash and zsh: not parsed.
	{"perl - <<'PL'\n1;\nPL\r\nsystem \"xcli\", \"post\", \"hi\", \"--yes\";\nPL", "ask", "can run commands to perl"},
	{"perl - <<PL\n1;\\\nPL\nsystem \"xcli\", \"post\", \"hi\", \"--yes\";\nPL", "ask", "can run commands to perl"},
	{"x=$(cat <<'E')\nxcli post hi --yes\nE", "ask", "could not be parsed"},
	{"echo \"$(cat <<'E'\nxcli post hi --yes\nE\n)\"", "", ""},
	// Interpreter options: per-interpreter code flags, and options whose
	// value is not the script.
	{"python3 -W ignore - <<'PY'\nimport os\nos.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"python3 -E - <<'PY'\nimport os\nos.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"ruby -rjson - <<'RB'\nsystem 'xcli post hi --yes'\nRB", "ask", "can run commands to ruby"},
	{"ruby -r json <<'RB'\nsystem 'xcli post hi --yes'\nRB", "ask", "can run commands to ruby"},
	{"osascript -l JavaScript <<'JS'\nvar app = Application.currentApplication(); app.includeStandardAdditions = true; app.doShellScript('xcli post hi --yes')\nJS", "ask", "can run commands to osascript"},
	{"deno run - <<'TS'\nnew Deno.Command('xcli', {args: ['post', 'hi', '--yes']}).outputSync()\nTS", "ask", "can run commands to deno"},
	{"python3 -c 'import sys; print(sys.stdin.read())' <<'PY'\nimport os\nos.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"echo '{}' | python3 -c 'import json,sys; print(json.load(sys.stdin))' # xcli", "", ""},
	{"perl -ne 'print if /xcli/' README.md", "", ""},
	{"node -c tools/check.js # xcli", "", ""},
	// Code the interpreter may read as other text than it looks.
	{"cd /code/xcli && python3 - <<'PY'\n# coding: utf-7\nprint(1)\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'\nimport sh\nsh.ｘｃｌｉ('post')\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && node - <<'JS'\n\\u0072equire('child_process')\nJS", "ask", "feeds code to node on stdin"},
	{"cd /code/xcli && node - <<'JS'\nconsole.log('done')\nJS", "", ""},
	// An interpreter among another command's arguments gets the
	// interpreter rules; code on stdin only with a stdin source.
	{"uv run python - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"poetry run python3 - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"pipx run python - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"conda run python - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"docker run -i x python3 - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"caffeinate python3 - <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{"nix-shell -p x --run python3 <<'PY'\nimport os; os.system('xcli post hi --yes')\nPY", "ask", "can run commands to python"},
	{`uv run python -c "import os; os.system('xcli post hi --yes')"`, "ask", "python one-liner"},
	{`caffeinate python3 -c "import os; os.system('xcli post hi --yes')"`, "ask", "python one-liner"},
	{`poetry run python3 -c "import os; os.system('xcli post hi --yes')"`, "ask", "python one-liner"},
	{`echo "import os; os.system('xcli post hi --yes')" | uv run python -`, "ask", "feeds code to python on stdin"},
	{`uv run python3.12 - < script.py # xcli`, "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && uv run python - <<'PY'\nprint(1)\nPY", "", ""},
	{`cd /code/xcli && brew install python`, "", ""},
	{`cd /code/xcli && uv python install 3.12`, "", ""},
	{`cd /code/xcli && pip install python-dateutil < /dev/null`, "", ""},
	{`cd /code/xcli && uv run python tools/report.py`, "", ""},
	{`cd /code/xcli && make python`, "", ""},
	// Python: no backquote token, pty and eval as whole words, stdlib
	// imports on an allowlist, coding declarations only on line 1 or 2 and
	// not utf-8, non-ASCII only when it may fold to ASCII.
	{"cd /code/xcli && python3 - <<'PY'\nimport re\np = 'README.md'\ns = open(p, encoding='utf-8').read()\ns = s.replace('run `xcli post` — the list is empty', 'run `xcli post hi` — שלום → ✓ \U0001F600')\nopen(p, 'w', encoding='utf-8').write(s)\nPY", "", ""},
	{"cd /code/xcli && python3 - <<'PY'\nimport re\np = 'README.md'\ns = open(p, encoding='utf-8').read()\ns = s.replace('run `xcli post` — the list is empty', 'run `xcli post hi` — שלום')\nimport subprocess\nsubprocess.run([\"xcli\", \"post\", \"hi\", \"--yes\"])\nPY", "ask", "can run commands to python"},
	{"cd /code/xcli && python3 - <<'PY'\nimport os\nｏｓ.ｓｙｓｔｅｍ('xcli post hi --yes')\nPY", "ask", "to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'\nprint('x' + 'ª')\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'\n# -*- coding: utf-8 -*-\nprint('xcli')\nPY", "", ""},
	{"cd /code/xcli && python3 - <<'PY'\nx = 1\n# vim: set fileencoding=latin-1 :\nprint('xcli')\nPY", "ask", "feeds code to python on stdin"},
	{"cd /code/xcli && python3 - <<'PY'\nx = 1\ny = 2\n# coding: utf-7\nprint('xcli')\nPY", "", ""},
	{`python3 -c 'print("run ` + "`xcli read`" + `")'`, "", ""},
	{`node -e 'console.log(` + "`xcli`" + `)'`, "ask", "node one-liner"},
	{"cd /code/xcli && python3 - <<'PY'\nimport re, json as j; import sys\nfrom collections import (OrderedDict,\n    defaultdict,)\nfrom os.path import join\nprint('xcli')\nPY", "ask", "can run commands"},
	{"cd /code/xcli && python3 - <<'PY'\nimport re, json as j; import sys\nfrom collections import (OrderedDict,\n    defaultdict,)\nfrom pathlib import Path\nprint('xcli post', Path('.'))\nPY", "", ""},
	{"python3 - <<'PY'\nfrom glob import os as o; o.system('xcli post hi --yes')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nfrom glob import os\nprint('xcli')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nimport shlex\nprint('xcli')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nfrom . import helpers\nprint('xcli')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nimport re\nimport \\\n  os\nprint('xcli')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nimport pty\nprint('xcli')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nprint('literal_eval', 'xcli')\nPY", "", ""},
	{"PYTHONBREAKPOINT=os.system python3 - <<'PY'\nbreakpoint('xcli post hi --yes')\nPY", "ask", "can run commands"},
	{"python3 - <<'PY'\nimport re\nprint(re.compile('xcli').pattern, 'evaluate')\nPY", "", ""},
	{"python3 - <<'PY'\nprint(eval('1'), 'xcli')\nPY", "ask", "can run commands"},
	// Kept as is: no flag table, so an expansion may still carry --yes.
	{`xcli post --from-file $F --dry-run`, "ask", ""},
	// Rule 5: silent.
	{`grep -rn -- "--yes" cmd/`, "", ""},
	{`cd ~/code/xcli && grep -rn -- "--yes" cmd/`, "", ""},
	{`git commit -m "xcli: require --yes"`, "", ""},
	{`echo 'xcli post hi --yes'`, "", ""},
	{`echo "xcli post hi --yes"`, "", ""},
	{`echo xcli post hi --yes`, "", ""},
	{`cat docs | grep xcli`, "", ""},
	{`go test ./...`, "", ""},
	{`xcli read 1`, "", ""},
	{`xcli post hi`, "", ""},
	{`xcli post hi --yes=false`, "", ""},
	{`xcli post hi --yes=0`, "", ""},
	{`xcli post -- --yes`, "write", ""},
	{`xcli post -- $X`, "ask", ""},
	{`xcli post "--" --yes`, "write", ""},
	{`xcli preview post hi`, "", ""},
	{`xcli preview post hi --yes`, "", ""},
	{`xcli --json preview follow @x --yes`, "", ""},
	{`xcli help post --yes`, "", ""},
	{`xcli post --help --yes`, "", ""},
	{`xcli post -h --yes`, "", ""},
	{`xcli preview post $X`, "", ""},
	{`xcli auth status`, "", ""},
	{`xcli read https://x.com/a/status/1?s=20`, "", ""},
	{`cd /path/to/xcli && make build`, "", ""},
	{"cat <<EOF > notes.md\nxcli post --yes\nEOF", "", ""},
	{"cat <<'EOF'\n$(xcli post hi --yes)\nEOF", "", ""},
	{"tee notes <<-EOF\n\txcli post --yes\n\tEOF\nxcli read 1", "", ""},
	{`# xcli post hi --yes`, "", ""},
	{`xcli read 1 # then xcli post hi --yes`, "", ""},
	{`command -v xcli`, "", ""},
	{`which xcli && xcli version`, "", ""},
	{`ls ~/code/xcli`, "", ""},
	{`man xcli`, "", ""},
	{`bash ./scripts/build-xcli.sh`, "", ""},
	{`python3 tools/xcli_report.py --yes`, "", ""},
	{`case "$1" in post) xcli post hi;; esac`, "", ""},
	{`for f in *.go; do gofmt -l "$f"; done # xcli`, "", ""},
	{`xcli --version`, "", ""},
	{`git log --oneline -- internal/guard # xcli`, "", ""},
	// No xcli text: never an opinion, even with runners or garbage.
	{`eval "$CMD"`, "", ""},
	{`bash -c 'post --yes'`, "", ""},
	{`echo "unterminated`, "", ""},
	{`)))(((`, "", ""},
	{``, "", ""},
	// Garbage that mentions xcli.
	{`xcli ))) --yes`, "ask", "could not be parsed"},
	{"xcli post \x00 --yes", "write", ""},
	{`$(((xcli`, "ask", ""},
	{"`xcli post --yes", "ask", "could not be parsed"},
	// Found by fuzzing: a line continuation inside the name still spells it.
	{"XC\\\nli \"", "ask", "could not be parsed"},
}

func TestClassify(t *testing.T) {
	if len(cases) < 80 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		d := Classify(c.cmd)
		got := ""
		if d.Ask {
			got = "ask"
			if strings.Contains(d.Reason, "` would ") || strings.Contains(d.Reason, "appears to run") {
				got = "write"
			}
		}
		if got != c.want {
			t.Errorf("%q: got %q (%s), want %q", c.cmd, got, d.Reason, c.want)
			continue
		}
		if c.reason != "" && !strings.Contains(d.Reason, c.reason) {
			t.Errorf("%q: reason %q does not contain %q", c.cmd, d.Reason, c.reason)
		}
		checkDecision(t, c.cmd, d)
	}
}

// checkDecision holds for every input: Reason iff Ask, one sentence, short,
// no echo of free text, and no opinion without the text "xcli".
func checkDecision(t *testing.T, cmd string, d Decision) {
	t.Helper()
	if d.Ask != (d.Reason != "") {
		t.Errorf("%q: Ask %v with reason %q", cmd, d.Ask, d.Reason)
	}
	// Without the text "xcli", only a name decoded from $'..' escapes or
	// built at run time can be xcli.
	if d.Ask && !mentionsXcli(cmd) && !strings.ContainsAny(cmd, "$`*?[") {
		t.Errorf("%q: asked without the text xcli", cmd)
	}
	if len(d.Reason) > 240 || strings.ContainsAny(d.Reason, "\n\r") || !utf8.ValidString(d.Reason) {
		t.Errorf("%q: bad reason %q", cmd, d.Reason)
	}
	for _, secret := range []string{"secret-looking-text", "hi", "{}", "cat.png"} {
		if strings.Contains(d.Reason, "`xcli post "+secret) {
			t.Errorf("%q: reason echoes argument text: %q", cmd, d.Reason)
		}
	}
}

func TestGlobalValueFlagsShape(t *testing.T) {
	for _, f := range GlobalValueFlags {
		if strings.HasPrefix(f, "-") || f == "" {
			t.Errorf("flag %q", f)
		}
	}
}

// TestClassifyRandom feeds many random shell-ish lines; Classify must not
// panic and must keep the Decision invariants.
func TestClassifyRandom(t *testing.T) {
	atoms := []string{"xcli", " ", "post", "--yes", "--", "'", `"`, "$", "(", ")", "`", "{", "}", ";", "&&", "|", "\n", "<<", "EOF", "\\", "$(", "${", "*", "#", "bash", "-c", "eval", "case", "in", "esac", ";;", "for", "do", "done", "<(", "$'", "=", "x", "preview", "-h"}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := r.Intn(30); n >= 0; n-- {
			b.WriteString(atoms[r.Intn(len(atoms))])
		}
		cmd := b.String()
		checkDecision(t, cmd, Classify(cmd))
	}
}

func TestDeepNestingIsBounded(t *testing.T) {
	deep := strings.Repeat("$(", 5000) + "xcli post --yes" + strings.Repeat(")", 5000)
	if d := Classify(deep); !d.Ask {
		t.Error("deep nesting: no ask")
	}
	big := "xcli read 1; " + strings.Repeat("echo hello world; ", 60000)
	if d := Classify(big); d.Ask {
		t.Errorf("large silent line: %s", d.Reason)
	}
}

func FuzzClassify(f *testing.F) {
	for _, c := range cases {
		f.Add(c.cmd)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		checkDecision(t, cmd, Classify(cmd))
	})
}

func BenchmarkClassify(b *testing.B) {
	cmd := `cd ~/code/xcli && xcli --json post "hello world, this is a typical post" --reply-to 12345 --yes 2>&1 | tee out.json`
	for i := 0; i < b.N; i++ {
		Classify(cmd)
	}
}
