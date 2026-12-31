import React from "react";
import { describe, test, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { RunHistory } from "../src/RunHistory.jsx";
import { splitSidebarSections } from "../src/session-sections.js";
describe("App run history component",()=>{
 const rows=[{id:"new",shared:true,runId:"r-new",runStatus:"waiting",runActionable:true,runTaskId:"t",runCreatedAt:"2026-12-02"},{id:"old",shared:true,runId:"r-old",runStatus:"waiting",runActionable:true,runTaskId:"t",runCreatedAt:"2026-12-01"}];
 const sections=()=>splitSidebarSections(rows,[],{groupRuns:true}).runs;
 test("expands and collapses, retaining toggle and actual session selection",()=>{
  const open=vi.fn();render(<RunHistory sections={sections()} renderSession={s=><button key={s.id} onClick={()=>open(s.id)}>{s.id}</button>}/>);
  expect(screen.queryByRole("button",{name:"old"})).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:/展开全部运行/}));
  fireEvent.click(screen.getByRole("button",{name:"old"}));expect(open).toHaveBeenCalledWith("old");
  fireEvent.click(screen.getByRole("button",{name:"收起运行历史"}));
  expect(screen.queryByRole("button",{name:"old"})).toBeNull();
  expect(screen.getByRole("button",{name:/1 条隐藏/})).toHaveAttribute("aria-expanded","false");
 });
 test.each([{activeId:"old"},{archived:true},{query:"old"}])("keeps active/archive/search visible: %j",props=>{
  render(<RunHistory sections={sections()} {...props} renderSession={s=><button key={s.id}>{s.id}</button>}/>);
  expect(screen.getByRole("button",{name:"old"})).toBeInTheDocument();
 });
});
