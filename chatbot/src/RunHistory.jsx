import React, { useState } from "react";

// renderSession is App's existing row: selection, context menu, pinning and
// responsive navigation all stay on the same path as ordinary conversations.
export function RunHistory({ sections, activeId = "", archived = false, query = "", renderSession }) {
  const [expanded, setExpanded] = useState(false);
  if (!sections) return null;
  const { actionable = [], operated = [], history = [] } = sections;
  const shown = expanded || archived || query ? history : history.filter((s) => s.id === activeId);
  const hidden = history.length - shown.length;
  const group = (title, rows, kind) => rows.length ? (
    <section className={`sidebar-run-group sidebar-run-${kind}`} aria-label={title}>
      <h3 className="section-label">{title} <span>{rows.length}</span></h3>
      {rows.map((session) => renderSession(session))}
    </section>
  ) : null;
  return <div className="sidebar-run-history">
    {group("待我处理", actionable, "actionable")}
    {group("已处理的运行", operated, "operated")}
    {history.length ? <section className="sidebar-run-group" aria-label="运行历史">
      <button type="button" className="sidebar-more sidebar-run-toggle" aria-expanded={expanded || archived || !!query}
        onClick={() => setExpanded((value) => !value)}>
        {expanded ? "收起运行历史" : `展开全部运行（${hidden} 条隐藏）`}
      </button>
      {shown.map((session) => renderSession(session))}
    </section> : null}
  </div>;
}
