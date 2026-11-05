#!/usr/bin/env bash
# Runs every command in docs/usage.md and checks the results.
#
#   scripts/try.sh                      everything, with a few short real turns
#   scripts/try.sh --no-model           only what calls no model
#   ENGINE=codex MODEL= scripts/try.sh  another CLI, with its default model
#
# It uses a temporary state directory and working directory, so your own sessions are
# not touched. Real turns use a little quota and leave short session files in the CLI's
# own directory. It installs and upgrades nothing: those run with --dry-run.
set -u

ENGINE=${ENGINE:-claude}
MODEL=${MODEL-haiku}
NO_MODEL=0
[ "${1:-}" = "--no-model" ] && NO_MODEL=1
BIN=${ONEAGENT_BIN:-oneagent}
command -v "$BIN" >/dev/null || { echo "找不到 $BIN；设置 ONEAGENT_BIN"; exit 2; }

WORK=$(mktemp -d "${TMPDIR:-/tmp}/oneagent-try.XXXXXX")
STATE=$WORK/state
CWD=$WORK/work
mkdir -p "$CWD"
chmod 700 "$WORK"
trap 'cleanup' EXIT
SESSION=
PASSED=0
FAILED=0
FAILURES=

oa() { "$BIN" "$@"; }

cleanup() {
	[ -n "$SESSION" ] && oa session stop --state-dir "$STATE" "$SESSION" >/dev/null 2>&1
	rm -rf "$WORK"
}

# show prints a command and its output, the way docs/usage.md does.
show() {
	echo
	echo "\$ oneagent $*" | sed "s# --state-dir $STATE##; s#$CWD#/tmp/demo#g"
	OUTPUT=$(oa "$@" 2>&1)
	CODE=$?
	echo "$OUTPUT" | sed "s#$CWD#/tmp/demo#g" | cut -c1-160
}

check() { # name, then a shell test as the remaining arguments
	local name=$1
	shift
	if "$@"; then
		echo "  ok    $name"
		PASSED=$((PASSED + 1))
	else
		echo "  FAIL  $name"
		FAILED=$((FAILED + 1))
		FAILURES="$FAILURES\n  $name"
	fi
}

succeeded() { [ "$CODE" = 0 ]; }
says() { echo "$OUTPUT" | grep -q -- "$1"; }
refused() { [ "$CODE" != 0 ]; }

status() { oa session show --state-dir "$STATE" --json "$SESSION" | grep -o '"status":"[a-z]*"' | head -1 | cut -d'"' -f4; }

wait_until() { # wait until status is one of the given values, up to 3 minutes
	local want=$1 i
	for i in $(seq 1 180); do
		case " $want " in *" $(status) "*) return 0 ;; esac
		sleep 1
	done
	return 1
}

echo "== CLI 管理"
show version
check "version" succeeded
show cli list
check "cli list 显示 $ENGINE" says "$ENGINE"
show cli list --all
check "cli list --all 显示所有支持的 CLI" says "pi"
show cli list --all --check
check "cli list --check 能运行" succeeded
show cli install --dry-run pi
check "install --dry-run 打印命令" says "pi-coding-agent"
show cli upgrade --dry-run "$ENGINE"
check "upgrade --dry-run 能运行" succeeded
show cli install --dry-run no-such-cli
check "不支持的 CLI 报错" refused
show cli models "$ENGINE"
check "cli models" succeeded
show cli usage
check "cli usage 能运行" succeeded

echo
echo "== 采集"
show sync --state-dir "$STATE"
check "sync（只读你的 CLI 目录，写入临时库）" succeeded
show session list --state-dir "$STATE" --all --limit 5
check "session list --all" succeeded

if [ "$NO_MODEL" = 1 ]; then
	echo
	echo "跳过了需要模型的部分。"
else
	echo
	echo "== Session（$ENGINE${MODEL:+, $MODEL}）"
	MODEL_ARGS=()
	[ -n "$MODEL" ] && MODEL_ARGS=(--model "$MODEL")

	show new --state-dir "$STATE" --engine "$ENGINE" --cwd "$CWD" "${MODEL_ARGS[@]}" --effort low --name demo "创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么"
	check "new" succeeded
	# new prints nothing but the session ID, so it can be captured directly.
	SESSION=$(printf '%s\n' "$OUTPUT" | tail -1)
	check "拿到 session ID" test -n "$SESSION"
	show session follow --state-dir "$STATE" --timeout 3m "$SESSION"
	check "follow 跟到结束" says "status=done"
	check "这一轮完成" wait_until "done failed"
	check "状态是 done" test "$(status)" = done
	check "CLI 确实创建了文件" test -f "$CWD/hello.txt"

	show session list --state-dir "$STATE"
	check "list 显示工作目录" says "$(basename "$CWD")"
	check "list 显示状态" says "done"
	show session show --state-dir "$STATE" "$SESSION"
	check "show" succeeded

	show session read --state-dir "$STATE" "$SESSION"
	check "read 默认视图有工具摘要" says "tool"
	show session read --state-dir "$STATE" --chat "$SESSION"
	check "read --chat 只有对话" succeeded
	if says "tool"; then check "read --chat 不含工具" false; fi
	show session read --state-dir "$STATE" --full "$SESSION"
	check "read --full" succeeded

	show session send --state-dir "$STATE" "$SESSION" "用一句话回答：hello.txt 里是什么"
	check "send" succeeded
	show session wait --state-dir "$STATE" --timeout 3m "$SESSION"
	check "wait 等到结束" succeeded
	check "第二轮完成" wait_until "done failed"
	show session read --state-dir "$STATE" --chat --tail 2 "$SESSION"
	check "第二轮记得上下文" says "hi"

	show session set --state-dir "$STATE" --effort medium "$SESSION"
	check "set 切换思考强度" succeeded
	show session send --state-dir "$STATE" "$SESSION" "只回答 OK"
	check "切换后的一轮" succeeded
	check "这一轮完成" wait_until "done failed"
	show session read --state-dir "$STATE" --full --tail 4 "$SESSION"
	check "transcript 记录了新强度" says "medium"

	show session compact --state-dir "$STATE" "$SESSION"
	if refused && says "不支持"; then
		echo "  --    $ENGINE 不支持压缩"
	else
		check "compact" succeeded
		check "压缩完成" wait_until "done failed"
		show session read --state-dir "$STATE" --full --tail 3 "$SESSION"
		check "transcript 记录了压缩结果" says "compacted"
	fi

	show session stop --state-dir "$STATE" "$SESSION"
	check "stop" succeeded
	check "状态是 stopped" test "$(status)" = stopped
	show session send --state-dir "$STATE" "$SESSION" "不应该成功"
	check "stopped 之后不能 send" refused
fi

echo
echo "通过 $PASSED，失败 $FAILED"
if [ "$FAILED" != 0 ]; then
	printf "失败的项目：%b\n" "$FAILURES"
	exit 1
fi
