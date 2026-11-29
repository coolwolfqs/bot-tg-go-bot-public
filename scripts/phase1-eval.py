#!/usr/bin/env python3
"""
Phase 1 (R174) 样本抽取与评测基线脚本：
  1. extract: 从 events.jsonl 按群组与处置类型分层抽取可回放样本（含上下文快照与账号关联），生成待人工标注 JSONL。
  2. report:  对已标注样本按群组/处置级别计算广告召回率、正常消息误处置率、审核覆盖率、模型不可用比例及 Wilson 95% 置信区间。
"""
import argparse
import collections
import json
import math
import random
import sys
from pathlib import Path


def wilson_ci(k: int, n: int, z: float = 1.96):
    if n <= 0:
        return (0.0, 0.0)
    p = k / n
    denom = 1.0 + z * z / n
    center = (p + z * z / (2 * n)) / denom
    margin = (z * math.sqrt((p * (1 - p) + z * z / (4 * n)) / n)) / denom
    return (max(0.0, center - margin), min(1.0, center + margin))


def load_events(path: Path):
    events = []
    with path.open("r", encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                continue
    return events


def cmd_extract(args):
    events = load_events(Path(args.events))
    chat_filter = set(args.chat_id or [])
    rng = random.Random(args.seed)

    by_corr = collections.defaultdict(list)
    by_user_history = collections.defaultdict(list)
    for ev in events:
        corr = ev.get("correlationId")
        if corr:
            by_corr[corr].append(ev)
        uid = ev.get("userId")
        if uid and ev.get("type") in ("message_allow", "decision", "appeal"):
            by_user_history[uid].append({
                "at": ev.get("at"),
                "type": ev.get("type"),
                "chatId": ev.get("chatId"),
                "messageId": ev.get("messageId"),
                "action": ev.get("action"),
                "outcome": ev.get("outcome"),
            })

    buckets = collections.defaultdict(list)
    for ev in events:
        etype = ev.get("type")
        if etype not in ("message_allow", "decision", "appeal"):
            continue
        cid = ev.get("chatId")
        if chat_filter and cid not in chat_filter:
            continue
        payload = ev.get("payload") or {}
        if etype == "message_allow":
            is_risky = bool(
                payload.get("isNewcomer")
                or payload.get("isForward")
                or payload.get("isEdited")
                or payload.get("hasPhoto")
                or (payload.get("uScore") or 0) > 0
                or (payload.get("cScore") or 0) > 0
            )
            bucket = "allow_risky" if is_risky else "allow_random"
        elif etype == "appeal":
            bucket = "appeal"
        else:
            bucket = f"decision_{ev.get('action') or 'other'}"
        buckets[bucket].append(ev)

    limits = {
        "allow_risky": args.allow_risky,
        "allow_random": args.allow_random,
        "decision_warn": args.per_decision,
        "decision_vote": args.per_decision,
        "decision_restrict": args.per_decision,
        "appeal": args.appeals,
    }

    samples = []
    for bucket, items in sorted(buckets.items()):
        limit = limits.get(bucket, args.per_decision)
        chosen = items if len(items) <= limit else rng.sample(items, limit)
        for ev in chosen:
            corr = ev.get("correlationId") or ""
            related = by_corr.get(corr, []) if corr else []
            model_obs = [r for r in related if r.get("type") == "model_observation"]
            actions = [r for r in related if r.get("type") == "action"]
            uid = ev.get("userId")
            samples.append({
                "sampleId": ev.get("eventId") or f"{ev.get('type')}-{ev.get('chatId')}-{ev.get('messageId')}-{ev.get('at')}",
                "stratum": bucket,
                "at": ev.get("at"),
                "chatId": ev.get("chatId"),
                "userId": uid,
                "messageId": ev.get("messageId"),
                "eventType": ev.get("type"),
                "action": ev.get("action"),
                "outcome": ev.get("outcome"),
                "detail": ev.get("detail"),
                "correlationId": corr,
                "strategyFingerprint": ev.get("strategyFingerprint"),
                "policyVersion": ev.get("policyVersion"),
                "contextSnapshot": ev.get("payload") or {},
                "modelObservations": model_obs,
                "actionReceipts": actions,
                "userTimelineCount": len(by_user_history.get(uid, [])) if uid else 0,
                "humanLabel": "",
                "humanCategory": "",
                "humanNote": "",
                "reviewer": "",
            })

    out_path = Path(args.output)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    with out_path.open("w", encoding="utf-8") as f:
        for s in samples:
            f.write(json.dumps(s, ensure_ascii=False) + "\n")

    summary = collections.Counter(s["stratum"] for s in samples)
    print(f"Wrote {len(samples)} samples to {out_path}")
    for k, v in sorted(summary.items()):
        print(f"  {k}: {v} (pool={len(buckets[k])})")


def cmd_report(args):
    samples = load_events(Path(args.samples))
    labeled = [s for s in samples if s.get("humanLabel") in ("ad", "normal", "insufficient")]
    print(f"Total samples: {len(samples)} | Labeled: {len(labeled)}")
    if not labeled:
        print("No labeled samples yet (set humanLabel to ad | normal | insufficient).")
        return

    by_group = collections.defaultdict(list)
    for s in labeled:
        by_group[str(s.get("chatId"))].append(s)
    by_group["ALL"] = labeled

    for grp, items in sorted(by_group.items()):
        ads = [s for s in items if s["humanLabel"] == "ad"]
        normals = [s for s in items if s["humanLabel"] == "normal"]
        ad_caught = [s for s in ads if s.get("eventType") == "decision"]
        normal_fp = [s for s in normals if s.get("eventType") == "decision"]
        model_calls = [s for s in items if s.get("modelObservations")]
        model_unavail = [
            s for s in model_calls
            if any(m.get("outcome") in ("fallback", "error", "timeout") for m in s.get("modelObservations", []))
        ]
        rec_lo, rec_hi = wilson_ci(len(ad_caught), len(ads))
        fp_lo, fp_hi = wilson_ci(len(normal_fp), len(normals))
        low_ad = " [样本不足]" if len(ads) < args.min_n else ""
        low_norm = " [样本不足]" if len(normals) < args.min_n else ""
        print(f"\n=== Group {grp} (labeled={len(items)}) ===")
        if ads:
            print(f"  Ad Recall:     {len(ad_caught)}/{len(ads)} = {len(ad_caught)/len(ads):.1%} (95% CI {rec_lo:.1%}–{rec_hi:.1%}){low_ad}")
        else:
            print("  Ad Recall:     N/A [样本不足]")
        if normals:
            print(f"  Normal FP:     {len(normal_fp)}/{len(normals)} = {len(normal_fp)/len(normals):.1%} (95% CI {fp_lo:.1%}–{fp_hi:.1%}){low_norm}")
        else:
            print("  Normal FP:     N/A [样本不足]")
        if model_calls:
            print(f"  Model Unavail: {len(model_unavail)}/{len(model_calls)} = {len(model_unavail)/len(model_calls):.1%}")


def main():
    p = argparse.ArgumentParser(description="Phase 1 (R174) sample extraction and baseline report")
    sub = p.add_subparsers(dest="cmd", required=True)

    pe = sub.add_parser("extract", help="Extract stratified samples from events.jsonl")
    pe.add_argument("--events", required=True, help="Path to events.jsonl")
    pe.add_argument("--output", required=True, help="Output JSONL path")
    pe.add_argument("--chat-id", type=int, action="append", help="Filter by chatId (repeatable)")
    pe.add_argument("--allow-risky", type=int, default=100)
    pe.add_argument("--allow-random", type=int, default=50)
    pe.add_argument("--per-decision", type=int, default=50)
    pe.add_argument("--appeals", type=int, default=50)
    pe.add_argument("--seed", type=int, default=42)
    pe.set_defaults(func=cmd_extract)

    pr = sub.add_parser("report", help="Compute baseline metrics from labeled JSONL")
    pr.add_argument("--samples", required=True, help="Path to labeled samples JSONL")
    pr.add_argument("--min-n", type=int, default=30, help="Minimum sample size before flagging [样本不足]")
    pr.set_defaults(func=cmd_report)

    args = p.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
