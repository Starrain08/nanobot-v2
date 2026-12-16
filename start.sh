#!/usr/bin/env bash
# ============================================================
#  nanobot-v2 launcher
#
#   ./start.sh             直接启动机器人（读取 bots.yaml）
#   ./start.sh -check      运行内置自检
#   ./start.sh <参数>      参数直通给 nanobot（如 -appid X -secret Y）
# ============================================================
set -uo pipefail
cd "$(dirname "$0")"

BIN="bin/nanobot"
# Go on Windows may append .exe to -o; pick the file that actually exists.
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) BIN="bin/nanobot.exe" ;;
esac

HOLD=0
MODE=run
case "${1:-}" in
  "")           HOLD=1 ;;                 # 双击/无参数：结束后停住窗口
  -check|check) MODE=check ;;
  *)            MODE=args ;;
esac

finish() {
  local ec=$1
  if [[ "$HOLD" == "1" && -t 0 ]]; then
    echo
    echo "------------------------------------------------"
    read -r -p "已结束（退出码 $ec）。按回车键退出..." _
  fi
  exit "$ec"
}

# 编译；没有 go 时回退到已编译的二进制
if ! command -v go >/dev/null 2>&1; then
  if [[ -x "$BIN" ]]; then
    echo "[提示] 未找到 go，使用已编译的 $BIN"
  else
    echo "[x] 未找到 go，也没有已编译的 $BIN" >&2
    echo "    请安装 Go 1.26+ 并加入 PATH（go.mod 要求），或先在有 Go 的环境编译一次" >&2
    finish 1
  fi
else
  if [[ -f cmd/nanobot/main.go ]]; then
    echo "[*] 同步插件优先级表 ..."
    go generate ./plugin/prio || { echo "[x] 优先级表同步失败" >&2; finish 1; }
  fi

  echo "[*] 编译 $BIN ..."
  mkdir -p bin
  buildlog="$(mktemp)"
  if ! go build -o "$BIN" ./cmd/nanobot 2>"$buildlog"; then
    if grep -q "no required module provides package" "$buildlog"; then
      echo "[*] 检测到新插件依赖，正在自动安装 ..."
      go mod tidy && go build -o "$BIN" ./cmd/nanobot || { cat "$buildlog" >&2; rm -f "$buildlog"; finish 1; }
    else
      cat "$buildlog" >&2
      echo "[x] 编译失败，请检查上面的错误" >&2
      rm -f "$buildlog"
      finish 1
    fi
  fi
  rm -f "$buildlog"
  echo "[*] 编译完成"
fi

case "$MODE" in
  check)
    echo "[*] 运行自检 ..."
    "$BIN" -check
    finish $?
    ;;
  run)
    if [[ ! -f bots.yaml ]]; then
      if [[ ! -f bots.yaml.example ]]; then
        echo "[x] 缺少 bots.yaml" >&2
        finish 1
      fi
      cp bots.yaml.example bots.yaml
      echo "[提示] 已从模板生成 bots.yaml"
      echo "       请填写 app_id / secret / super_openids 后重新运行"
      finish 1
    fi
    if grep -qE "填入|102000001" bots.yaml; then
      echo "[提示] bots.yaml 里还有未填写的占位符（app_id / secret），请先编辑" >&2
      finish 1
    fi
    # 预热不再单独起进程：机器人自己会在后台并行预热（prefetch.Start），
    # 单独跑一次 -prefetch 只会把 floatbox/zbputils 的初始化日志重复一遍。
    # 需要手动预热时仍可执行：bin/nanobot -prefetch
    echo "[*] 启动机器人（Ctrl+C 退出）..."
    "$BIN" -config bots.yaml
    finish $?
    ;;
  *)
    "$BIN" "$@"
    finish $?
    ;;
esac
