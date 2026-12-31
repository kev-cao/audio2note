import { useEffect, useRef, useState } from "react";
import { api, type Skill } from "./api";
import { Icon } from "./Icon";
import { Option } from "./StartPanel";

/** A dropdown for choosing any number of skills. Each change saves right away. */
export function SkillPicker({ initial }: { initial: Skill[] }) {
  const [skills, setSkills] = useState(initial);
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const box = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const saving = useRef<Promise<unknown>>(Promise.resolve());

  useEffect(() => {
    if (!open) return;
    list.current?.scrollIntoView({ block: "nearest" });
    const outside = (e: Event) => { if (!box.current?.contains(e.target as Node)) setOpen(false); };
    const events = ["pointerdown", "focusin"];
    events.forEach((name) => document.addEventListener(name, outside));
    return () => events.forEach((name) => document.removeEventListener(name, outside));
  }, [open]);

  const toggle = (skill: Skill) => {
    const next = skills.map((s) => (s.name === skill.name ? { ...s, enabled: !s.enabled } : s));
    setSkills(next);
    setError("");
    // One at a time, so quick clicks can't be saved out of order.
    saving.current = saving.current
      .then(() => api.saveSkills(next.filter((s) => s.enabled).map((s) => s.name)))
      .catch(async (e) => {
        setError(`That change wasn’t saved. ${(e as Error).message}`);
        await api.skills().then(setSkills, () => {});
      });
  };

  const on = skills.filter((s) => s.enabled);
  return (
    <div className="field" ref={box} onKeyDown={(e) => {
      if (e.key !== "Escape" || !open) return;
      setOpen(false);
      button.current?.focus();
    }}>
      <div className="picker">
        <button ref={button} type="button" aria-expanded={open} aria-controls="skill-list" aria-label={`Claude skills: ${on.map((s) => s.name).join(", ") || "none"}`} onClick={() => setOpen(!open)}>
          <span>{on.length === 0 ? "None" : on.map((s) => s.name).join(", ")}</span>
          {on.length > 1 && <span className="muted">{on.length} selected</span>}
          <Icon name="down" />
        </button>
        {open && (
          <div id="skill-list" className="picker-list" role="group" aria-label="Claude skills" ref={list}>
            {skills.map((s) => <Option key={s.name} label={s.name} hint={s.description} checked={s.enabled} onChange={() => toggle(s)} />)}
          </div>
        )}
      </div>
      {error && <p className="notice bad" role="alert">{error}</p>}
    </div>
  );
}
