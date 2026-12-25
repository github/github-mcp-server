# AIFMA + INTE Dashboard Layout Blueprint

## Global shell
- Header: OBSOFTWARE@COPYRIGHT.ITC wordmark, environment indicator, user role, notification center.
- Primary navigation: Overview / INTE / AIFMA / Approvals / Exceptions / Audit / Settings.
- Persistent safety strip in non-production: “Blueprint / simulated data — no financial actions enabled.”

## Overview
Top KPI cards: Active workflows, Awaiting approval, Human review, Completed this period.
Middle: workflow-state distribution and recent event timeline.
Bottom: stale-data warnings, reconciliation queue, SLA escalations.

## INTE
Tabs: Portfolio / Dividends / Treasury Simulator / Wallet & ICP / Reconciliation.
Each financial figure shows currency, as-of timestamp, source, and evidence status.
Projected values use a distinct visual treatment and are excluded from actual totals.

## AIFMA
Tabs: Task Board / Weekly Assessments / Approval Inbox / Exceptions / Audit.
Task cards show owner, priority, due date, state, SLA age, and required evidence.
Compensation preparation ends at “Approved for payroll export”; no payment action exists in blueprint mode.

## Approval detail panel
Show exact requested action, affected record, environment, amount/currency if applicable, destination/network if applicable, evidence, risks, approver, expiry, and decision history. Approval buttons are absent in blueprint prototype; use static state examples only.

## Visual language
Continue INTE navy/black and gold identity with radiant blue navigation accents. Use accessible contrast and explicit labels; do not rely on color alone.
