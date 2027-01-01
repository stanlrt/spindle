# Upkeep: repair broken gate `full` on trunk

Trigger: `trunk-broken:full`
Trunk commit: `5249c1ba14a876ccde31e8c967fc7cb65dd4f2e0`
Priority: `trunk-repair`

## Problem

blocking gate "full" failed on trunk commit 5249c1b

## Goal

Repair trunk so gate `full` passes cleanly without weakening the gate rule.
