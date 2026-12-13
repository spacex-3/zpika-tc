"""Send grouped R2 threshold transitions from the collector host only."""
import json
import os
import sys
import urllib.parse
import urllib.request
from pathlib import Path


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def push(message):
    url = urllib.parse.urlsplit(os.environ["R2_BARK_URL"])
    if url.scheme != "https" or not url.hostname or not url.path.strip("/") or url.query:
        raise ValueError("invalid notification endpoint")
    data = dict(title="R2 用量提醒", body=message, group="R2")
    req = urllib.request.Request(url.geturl(), data=json.dumps(data, ensure_ascii=False).encode(),
                                 headers={"Content-Type": "application/json"})
    with urllib.request.build_opener(NoRedirect).open(req, timeout=10) as response:
        if json.load(response).get("code") != 200:
            raise ValueError("notification rejected")


def alerts(snapshot, previous):
    used = snapshot["AllBytes"]
    metrics = [
        ("current", "账户当前存储", used, 10**10),
        ("average", "近 30 日平均峰值", sum(snapshot["Peaks"]) / 30, 10**10),
        ("a", "A 类请求", snapshot["ClassA"], 10**6),
        ("b", "B 类请求", snapshot["ClassB"], 10**7),
    ]
    levels, messages = {}, []
    for key, label, value, limit in metrics:
        percent = 100 * value / limit
        level = max(t for t in (0, 70, 85, 95) if percent >= t)
        levels[key] = level
        if level > previous.get(key, 0):
            amount = f"{value / 1e9:.2f} GB" if limit == 10**10 else f"{value:,} 次"
            messages.append(f"{label}达 {level}% 预警线，当前 {amount}（{percent:.2f}%）")
    levels["pause"] = used >= 9_000_000_000
    if levels["pause"] != previous.get("pause", False):
        messages.append("账户已达 9 GB，触发图床上传保护" if levels["pause"] else
                        "账户采样已回落至 9 GB 以下")
    return levels, messages


def notify(snapshot, path):
    previous = json.loads(path.read_text()) if path.exists() else {}
    levels, messages = alerts(snapshot, previous)
    if messages:
        push("\n".join(messages))
    if previous != levels:
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps(levels))
        tmp.replace(path)


if __name__ == "__main__":
    try:
        if sys.argv[1:] == ["--test"]:
            push("这是图床 R2 预警测试，未触发容量限制。")
        else:
            notify(json.load(sys.stdin), Path(os.environ["R2_ALERT_STATE"]))
    except Exception as exc:
        sys.exit("R2 alert failed: " + type(exc).__name__)
