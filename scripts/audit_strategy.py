#!/usr/bin/env python3
"""Static audit of a ConditionalActionStrategy JSON against the authoring traps.

Usage: ./scripts/audit_strategy.py strategies/<slug>/strategy.json

Exit 0 = clean, 1 = findings printed. Catches what both validators accept but the runtime
executes wrongly. ROI_PCT is read at runtime only when it is chained under the BUY whose
fill prices it; a ROI_PCT with no BUY above it is still a finding.
"""
import json
import sys

VENUES = {"POLYMARKET", "LIMITLESS", "BASE_STOCKS", "HYPERLIQUID"}
EXITS = {"MOVE_TO_WALLET", "SELL_MARKET_OUTCOME"}
TIME_SIGNALS = {"TIME_SINCE_GROUP_SECONDS", "TIME_TO_CLOSE_SECONDS", "TIME"}


def has_buy_above(nid, nodes, parents):
    """Whether an ACTION ancestor of nid is a BUY (its fill prices ROI_PCT)."""
    seen = set()
    stack = list(parents.get(nid, []))
    while stack:
        x = stack.pop()
        if x in seen:
            continue
        seen.add(x)
        n = nodes.get(x) or {}
        a = n.get("action") or {}
        if a.get("action_type") == "BUY_MARKET_OUTCOME":
            return True
        stack.extend(parents.get(x, []))
    return False


def main(path):
    d = json.load(open(path))
    problems, notes = [], []
    nodes = {n["node_id"]: n for n in d.get("nodes", [])}
    if not nodes:
        return fail(["no nodes"])
    parents = {}
    for e in d.get("edges", []):
        parents.setdefault(e["to_node_id"], []).append(e["from_node_id"])

    for n in d["nodes"]:
        c, a = n.get("condition"), n.get("action")
        if c:
            sig = c.get("signal")
            if sig == "PNL_USD":
                problems.append(
                    f"{n['node_id']}: signal PNL_USD is stored but never read at runtime — "
                    "use an absolute IMPLIED_PROBABILITY/PRICE_USD threshold"
                )
            if sig == "ROI_PCT" and not has_buy_above(n["node_id"], nodes, parents):
                problems.append(
                    f"{n['node_id']}: ROI_PCT has no BUY above it — the runtime prices it from the "
                    "fill (cost + entry fee) of the BUY it is chained under"
                )
            if c.get("reference"):
                problems.append(f"{n['node_id']}: reference.mode is never read at runtime")
            if c.get("conjuncts") or c.get("stabilizers"):
                problems.append(f"{n['node_id']}: conjuncts/stabilizers are dropped at import")
            venue = (c.get("watch") or {}).get("venue")
            # A time condition carries no venue semantics — the perp compiler emits
            # TIME_SINCE_GROUP_SECONDS with watch.venue = HYPERLIQUID and all three validators
            # (desk create, CLI validate/preview, product strategy_validate) accept it.
            if sig in TIME_SIGNALS:
                pass
            elif venue in ("BASE_STOCKS", "HYPERLIQUID") and sig not in ("PRICE_USD", "ROI_PCT"):
                problems.append(f"{n['node_id']}: {venue} condition must use PRICE_USD, got {sig}")
            elif venue not in ("BASE_STOCKS", "HYPERLIQUID") and sig == "PRICE_USD":
                problems.append(f"{n['node_id']}: PRICE_USD on {venue} is rejected by the server")
            th = c.get("threshold")
            if sig == "IMPLIED_PROBABILITY" and isinstance(th, (int, float)) and not (0.01 <= th <= 0.99):
                if th == 0 and n["node_id"] == d.get("root_node_id"):
                    notes.append(f"{n['node_id']}: threshold 0 on the root gate = fire immediately (intended for an unconditional entry)")
                else:
                    problems.append(f"{n['node_id']}: probability threshold {th} outside [0.01, 0.99]")
        if a:
            venue = (a.get("target") or {}).get("venue")
            if venue and venue not in VENUES:
                problems.append(f"{n['node_id']}: venue {venue} is not stored by the server")
            if a.get("action_type") == "SELL_MARKET_OUTCOME":
                notes.append(f"{n['node_id']}: SELL only closes a position opened earlier in this plan")
            if a.get("target", {}).get("leverage") is not None and venue != "HYPERLIQUID":
                problems.append(f"{n['node_id']}: leverage is HYPERLIQUID-only")

    # every position that is a perp/stock needs an exit watching its own venue
    exits_by_source = {}
    for e in d.get("edges", []):
        exits_by_source.setdefault(e["from_node_id"], []).append(e["to_node_id"])
    for nid, n in nodes.items():
        a = n.get("action")
        if not a or a.get("action_type") != "BUY_MARKET_OUTCOME":
            continue
        venue = (a.get("target") or {}).get("venue")
        if venue not in ("HYPERLIQUID", "BASE_STOCKS"):
            continue
        kids = [nodes[k].get("condition", {}) for k in exits_by_source.get(nid, []) if k in nodes]
        own = [c for c in kids if (c.get("watch") or {}).get("venue") == venue]
        if not own:
            problems.append(
                f"{nid}: {venue} position has no exit watching its own market "
                "(only other-venue or time exits) — risk is uncapped until the leader closes"
            )

    # polymorphic allocation sanity
    for g in d.get("decision_groups", []):
        if g.get("mode") == "SPLIT_100":
            acts = [nodes[x].get("action", {}) for x in g.get("action_node_ids", []) if x in nodes]
            total = sum(float(a.get("allocation_pct") or 0) for a in acts)
            if abs(total - 100) > 1e-6:
                problems.append(f"group {g.get('group_id')}: SPLIT_100 sums to {total}, not 100")

    print(f"{path}: {len(d.get('nodes', []))} nodes, principal ${d.get('initial_principal_usd')}")
    for p in problems:
        print("  FAIL", p)
    for n_ in notes:
        print("  note", n_)
    if not problems:
        print("  clean")
    return 1 if problems else 0


def fail(msgs):
    for m in msgs:
        print("  FAIL", m)
    return 1


if __name__ == "__main__":
    if len(sys.argv) != 2:
        print(__doc__)
        sys.exit(2)
    sys.exit(main(sys.argv[1]))
