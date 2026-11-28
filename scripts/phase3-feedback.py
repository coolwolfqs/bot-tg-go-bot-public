#!/usr/bin/env python3
"""
Phase 3 (R176) 按需多模态与持续反馈闭环周报脚本：
  1. 视觉审核统计：带图/无字图样本量、视觉触发数、平均/P95 延迟、模型不可用比例、判定分布。
  2. 申诉与高误伤规则巡检：关联申诉与历史决策，列出高频关联规则供人工复核。
  3. 策略指纹版本回归：按 strategyFingerprint 汇总处置分布，提供回滚依据。
"""
import argparse
import collections
import json
from pathlib import Path


def percentile(vals, p):
    if not vals:
        return 0
    s = sorted(vals)
    idx = min(len(s) - 1, max(0, int(round((p / 100.0) * (len(s) - 1)))))
    return s[idx]


def main():
    p = argparse.ArgumentParser(description="Phase 3 (R176) multimodal and feedback loop report")
    p.add_argument("--events", required=True, help="Path to events.jsonl")
    args = p.parse_args()

    events = []
    with Path(args.events).open("r", encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                continue

    # 1. Multimodal / vision telemetry
    photo_obs = 0
    uncaptioned_obs = 0
    vision_triggered = 0
    vision_latencies = []
    vision_cats = collections.Counter()
    vision_unavail = 0

    # 2. Appeals & rule attribution
    appeals = []
    decisions_by_user = collections.defaultdict(list)
    by_fingerprint = collections.defaultdict(collections.Counter)

    for ev in events:
        etype = ev.get("type")
        payload = ev.get("payload") or {}
        if etype == "model_observation":
            if payload.get("hasPhoto"):
                photo_obs += 1
            if payload.get("uncaptionedPhoto"):
                uncaptioned_obs += 1
            if payload.get("visionTriggered"):
                vision_triggered += 1
                if isinstance(ev.get("durationMs"), (int, float)):
                    vision_latencies.append(ev["durationMs"])
                if ev.get("outcome") in ("fallback", "error", "timeout"):
                    vision_unavail += 1
                else:
                    vision_cats[ev.get("modelCategory") or "unknown"] += 1
        elif etype == "decision":
            uid = ev.get("userId")
            if uid:
                decisions_by_user[uid].append(ev)
            fp = (ev.get("strategyFingerprint") or "unknown")[:12]
            by_fingerprint[fp][ev.get("action") or "other"] += 1
        elif etype == "appeal":
            appeals.append(ev)

    print(f"=== Phase 3 Multimodal & Feedback Report ({len(events)} events) ===")
    print("\n[1] Vision / Multimodal Review")
    print(f"  Photo observations:       {photo_obs} (uncaptioned={uncaptioned_obs})")
    print(f"  Vision triggered:         {vision_triggered}")
    if vision_latencies:
        avg_ms = sum(vision_latencies) / len(vision_latencies)
        print(f"  Vision latency:           avg={avg_ms:.0f}ms, p95={percentile(vision_latencies, 95):.0f}ms")
        print(f"  Vision unavailable:       {vision_unavail}/{vision_triggered} ({vision_unavail/vision_triggered:.1%})")
        print(f"  Vision categories:        {dict(vision_cats)}")

    print("\n[2] Appeals & Top Associated Rules")
    appeal_rules = collections.Counter()
    for ap in appeals:
        uid = ap.get("userId")
        if uid and decisions_by_user.get(uid):
            last_dec = decisions_by_user[uid][-1]
            rule_id = (last_dec.get("payload") or {}).get("ruleId") or (last_dec.get("detail") or "").split(";")[0]
            if rule_id:
                appeal_rules[rule_id] += 1
    print(f"  Total appeal events:      {len(appeals)}")
    if appeal_rules:
        print("  Top rules linked to appealing users:")
        for rule, cnt in appeal_rules.most_common(10):
            print(f"    - {rule}: {cnt}")

    print("\n[3] Strategy Fingerprint Regression Summary (latest 5)")
    for fp, counts in list(by_fingerprint.items())[-5:]:
        print(f"  fp={fp}: {dict(counts)}")


if __name__ == "__main__":
    main()
