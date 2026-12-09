#!/usr/bin/env python3
import argparse
import os
import pwd
import re
import subprocess
import sys
from pathlib import Path


def validate_username(username):
    if len(username) > 32 or not re.fullmatch(r"[a-z_][a-z0-9_-]*\$?", username):
        raise ValueError("用户名须以字母或下划线开头，仅含小写字母、数字、下划线、连字符，最长 32 个字符")


def validate_public_keys(public_keys):
    keys = [line.strip() for line in public_keys.splitlines() if line.strip()]
    if not keys:
        raise ValueError("SSH 公钥不能为空")
    for index, key in enumerate(keys, 1):
        result = subprocess.run(
            ["ssh-keygen", "-l", "-f", "/dev/stdin"],
            input=key + "\n",
            text=True,
            capture_output=True,
        )
        if result.returncode != 0:
            raise ValueError(f"第 {index} 把 SSH 公钥无效，请粘贴 .pub 文件中的完整内容")
    return "\n".join(keys)


def main():
    parser = argparse.ArgumentParser(description="创建 Linux 用户并配置 SSH 公钥")
    parser.add_argument("username", nargs="?", help="新用户名")
    parser.add_argument("public_key", nargs="?", help="完整 SSH 公钥；多把公钥请换行分隔，并用引号括起来")
    args = parser.parse_args()

    if os.geteuid() != 0:
        print("错误：请使用 root 或 sudo 运行", file=sys.stderr)
        return 1

    username = (args.username or input("用户名: ")).strip()
    public_key = (args.public_key or input("SSH 公钥: ")).strip()

    try:
        validate_username(username)
        public_keys = validate_public_keys(public_key)
        try:
            pwd.getpwnam(username)
        except KeyError:
            pass
        else:
            raise ValueError(f"用户 {username} 已存在")

        home = Path("/data1") / username
        home.parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            ["useradd", "-m", "-U", "-G", "HwHiAiUser,docker", "-d", str(home), "-s", "/bin/bash", username],
            check=True,
        )

        account = pwd.getpwnam(username)
        ssh_dir = home / ".ssh"
        authorized_keys = ssh_dir / "authorized_keys"
        ssh_dir.mkdir(mode=0o700, exist_ok=True)
        authorized_keys.write_text(public_keys + "\n", encoding="utf-8")
        ssh_dir.chmod(0o700)
        authorized_keys.chmod(0o600)
        os.chown(ssh_dir, account.pw_uid, account.pw_gid)
        os.chown(authorized_keys, account.pw_uid, account.pw_gid)
    except (ValueError, subprocess.CalledProcessError) as exc:
        print(f"错误：{exc}", file=sys.stderr)
        return 1

    print(f"用户 {username} 创建成功")
    print(f"家目录：{home}")
    print(f"SSH 公钥：{authorized_keys}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
