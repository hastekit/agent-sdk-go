import { useEffect, useMemo, useState } from "react";
import { fetchAgentSkills, type SkillInfo } from "../api";

const STORAGE_KEY = "hastekit-skills";

function savedChoices(): Record<string, boolean> {
  try { return JSON.parse(localStorage.getItem(STORAGE_KEY) || "{}"); } catch { return {}; } // storage unavailable
}

// useAgentSkills loads the skills of the agent the chat is pointed at and holds
// which of its optional ones the user turned off. alwaysOn skills can't be
// turned off. Choices are remembered by skill name once per browser, and only
// names among this agent's optional skills are sent (as `disabled`).
export function useAgentSkills(agentName: string) {
  const [skills, setSkills] = useState<{ alwaysOn: SkillInfo[]; optional: SkillInfo[] }>({ alwaysOn: [], optional: [] });
  const [error, setError] = useState("");
  const [choices, setChoices] = useState<Record<string, boolean>>(savedChoices);

  useEffect(() => {
    setSkills({ alwaysOn: [], optional: [] });
    setError("");
    if (!agentName) return;
    let cancelled = false;
    fetchAgentSkills(agentName)
      .then(loaded => { if (!cancelled) setSkills(loaded); })
      .catch(err => { if (!cancelled) setError(String(err)); });
    return () => { cancelled = true; };
  }, [agentName]);

  const toggle = (name: string, enabled: boolean) => {
    const next = { ...choices, [name]: enabled };
    setChoices(next);
    try { localStorage.setItem(STORAGE_KEY, JSON.stringify(next)); } catch { /* storage unavailable */ }
  };

  // What to send: the agent's optional skills turned off.
  const disabled = useMemo(
    () => skills.optional.filter(skill => choices[skill.name] === false).map(skill => skill.name),
    [skills.optional, choices]
  );

  return { ...skills, error, choices, toggle, disabled };
}
