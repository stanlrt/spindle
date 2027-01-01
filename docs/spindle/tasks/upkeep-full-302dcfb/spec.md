# Upkeep: repair broken gate `full` on trunk

Trigger: `trunk-broken:full`
Trunk commit: `302dcfbda614710aa121cd940bcb7b956c185f6c`
Priority: `trunk-repair`

## Problem

blocking gate "full" failed on trunk commit 302dcfb

## Goal

Repair trunk so gate `full` passes cleanly without weakening the gate rule.
