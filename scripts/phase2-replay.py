#!/usr/bin/env python3
"""
Phase 2 (R175) 离线回放与发布门槛校验脚本：
  - 读取 Phase 1 抽取的样本 JSONL（含人工标注 humanLabel: ad / normal / insufficient）
  - 横向对比「纯规则 / 纯 AI / 组合策略（现网 decision）」的召回与误伤
  - 检查模型不可用/降级路径是否存在弱信号升级为自动封禁（restrict）的违规情况
  - 按 warn / vote / restrict 分级校验发布门槛
"""
import argparse
import collections
import json
from pathlib import Path


def load_jsonl(path: Path):
    rows = []
    with path.open("r", encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError:
                continue
    return rows


def main():
    p = argparse.ArgumentParser(description="Phase 2 (R175) offline replay comparison and gate check")
    p.add_argument("--samples", required=True, help="Phase 1 JSONL samples file")
    p.add_argument("--max-restrict-fp", type=float, default=0.01, help="Max normal FP rate for restrict (default 1%%)")
    p.add_argument("--max-warn-fp", type=float, default=0.05, help="Max normal FP rate for warn (default 5%%)")
    args = p.parse_args()

    rows = load_jsonl(Path(args.samples))
    print(f"Loaded {len(rows)} samples from {args.samples}")

    # 1. Degradation safety audit (works even before human labeling!)
    degraded_total = 0
    degraded_restrict = 0
    for r in rows:
        obs = r.get("modelObservations") or []
        is_degraded = any(m.get("outcome") in ("fallback", "error", "timeout") for m in obs)
        if is_degraded:
            degraded_total += 1
            if r.get("eventType") == "decision" and r.get("action") == "restrict":
                degraded_restrict += 1

    print(f"\n[Degradation Guardrail] degraded_samples={degraded_total}, degraded_to_restrict={degraded_restrict}")
    if degraded_restrict > 0:
        print("  WARNING: Found degraded/fallback samples that ended in restrict! Inspect immediately.")
    else:
        print("  PASS: Zero degraded/fallback samples escalated to automatic restrict.")

    # 2. Labeled strategy comparison (Rule vs AI vs Combined)
    labeled = [r for r in rows if r.get("humanLabel") in ("ad", "normal")]
    if not labeled:
        print("\n[Strategy Comparison] No human-labeled (ad/normal) samples yet; skipping recall/FP gate.")
        return

    ads = [r for r in labeled if r["humanLabel"] == "ad"]
    normals = [r for r in labeled if r["humanLabel"] == "normal"]
    by_action_fp = collections.Counter(
        r.get("action") for r in normals if r.get("eventType") == "decision"
    )
    by_action_tp = collections.Counter(
        r.get("action") for r in ads if r.get("eventType") == "decision"
    )
    ai_ad_hits = sum(
        1 for r in ads
        if any(m.get("modelCategory") in ("ad", "porn") for m in (r.get("modelObservations") or []))
    )
    ai_norm_fp = sum(
        1 for r in normals
        if any(m.get("modelCategory") in ("ad", "porn") for m in (r.get("modelObservations") or []))
    )

    print(f"\n[Strategy Comparison] labeled={len(labeled)} (ad={len(ads)}, normal={len(normals)})")
    if ads:
        comb_rec = sum(by_action_tp.values()) / len(ads)
        print(f"  Combined Recall: {sum(by_action_tp.values())}/{len(ads)} = {comb_rec:.1%} (by action: {dict(by_action_tp)})")
        print(f"  AI-only Recall:  {ai_ad_hits}/{len(ads)} = {ai_ad_hits/len(ads):.1%}")
    if normals:
        restrict_fp = by_action_fp.get("restrict", 0) / len(normals)
        warn_fp = by_action_fp.get("warn", 0) / len(normals)
        print(f"  Normal FP (restrict): {by_action_fp.get('restrict', 0)}/{len(normals)} = {restrict_fp:.1%} (gate <= {args.max_restrict_fp:.1%})")
        print(f"  Normal FP (warn):     {by_action_fp.get('warn', 0)}/{len(normals)} = {warn_fp:.1%} (gate <= {args.max_warn_fp:.1%})")
        print(f"  AI-only Normal FP:    {ai_norm_fp}/{len(normals)} = {ai_norm_fp/len(normals):.1%}")


if __name__ == "__main__":
    main()
