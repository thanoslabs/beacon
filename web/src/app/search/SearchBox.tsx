import { useEffect, useId, useState, type KeyboardEvent, type Ref } from "react";
import { useNavigate } from "react-router";
import { errorMessage } from "../../api/client";
import { StatusBadge } from "../../pages/alerts/Badges";
import { useSearch, useSettled } from "./queries";
import { groupResults, pathOf, searchBoxAttribute, shortcutLabel, type SearchResult } from "./results";

/**
 * One box that finds alerts, notes, people and what the configuration
 * defines. The results are a list grouped by kind under the box: the arrow
 * keys move through them, Enter opens one, Escape closes the list and then
 * empties the box. The API decides what is found and what the person may
 * see; the box only shows it.
 */
export function SearchBox({ inputRef }: { inputRef?: Ref<HTMLInputElement> }) {
  const navigate = useNavigate();
  const id = useId();
  const [text, setText] = useState("");
  const [active, setActive] = useState(0);
  const [closed, setClosed] = useState(false);
  // The text in the box when an Enter was pressed before its results
  // came: the first of them opens once they do. The Enter is forgotten as
  // soon as any answer for the text comes, even one with nothing in it, and
  // when the search fails, the text changes or the box loses the focus, so
  // that nothing is opened later by surprise.
  const [enterFor, setEnterFor] = useState<string | null>(null);
  // The result that a remembered Enter opens.
  const [chosen, setChosen] = useState<SearchResult | null>(null);
  const settled = useSettled(text);
  const search = useSearch(settled);

  const typed = text.trim() !== "";
  const answer = typed ? search.data : undefined;
  // Whether the results are for what is in the box now. Until they are,
  // the last ones stay on show, and Enter opens none of them.
  const fresh = answer !== undefined && answer.q === text.trim();
  const results: SearchResult[] = answer?.results ?? [];
  const groups = groupResults(results);
  // The order in which the arrow keys move: the order shown.
  const shown = groups.flatMap((group) => group.results);
  const open = typed && !closed && (answer !== undefined || search.isError);
  const current = Math.min(active, Math.max(0, shown.length - 1));
  const optionId = (index: number) => `${id}-option-${index}`;

  function openResult(result: SearchResult | undefined) {
    if (result !== undefined) {
      void navigate(pathOf(result));
    }
  }

  if (enterFor !== null && (fresh || search.isError || enterFor !== text.trim())) {
    // Settled while rendering, so that the Enter is used at most once.
    setEnterFor(null);
    const first = fresh && !search.isError && enterFor === text.trim() ? shown[0] : undefined;
    if (first !== undefined) {
      setChosen(first);
    }
  }
  useEffect(() => {
    if (chosen !== null) {
      void navigate(pathOf(chosen));
    }
  }, [chosen, navigate]);

  function onKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    switch (event.key) {
      case "ArrowDown":
      case "ArrowUp": {
        if (shown.length === 0) {
          return;
        }
        event.preventDefault();
        setClosed(false);
        const by = event.key === "ArrowDown" ? 1 : -1;
        setActive(open ? (current + by + shown.length) % shown.length : 0);
        break;
      }
      case "Home":
      case "End":
        if (open && shown.length > 0) {
          event.preventDefault();
          setActive(event.key === "Home" ? 0 : shown.length - 1);
        }
        break;
      case "Enter":
        if (!typed) {
          break;
        }
        event.preventDefault();
        if (fresh) {
          if (open) {
            openResult(shown[current]);
          }
        } else {
          // The results on show are for other text: open the first result
          // of this text once it comes.
          setEnterFor(text.trim());
        }
        break;
      case "Escape":
        setEnterFor(null);
        if (open) {
          event.preventDefault();
          setClosed(true);
        } else if (text !== "") {
          event.preventDefault();
          setText("");
        }
        break;
    }
  }

  // What a screen reader is told once the results change.
  let said = "";
  if (open && search.isError) {
    said = "The search failed.";
  } else if (open && answer !== undefined) {
    said = shown.length === 0 ? `Nothing found for ${answer.q}.` : `${shown.length} ${shown.length === 1 ? "result" : "results"}.`;
  }

  let index = -1;
  return (
    <div className="search">
      <div className="search-field">
        <svg className="search-icon" width="18" height="18" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
          <circle cx="11" cy="11" r="7" fill="none" stroke="currentColor" strokeWidth="2" />
          <path d="m20 20-3.5-3.5" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
        </svg>
        <label htmlFor={`${id}-input`} className="visually-hidden">
          Search Beacon
        </label>
        <input
          ref={inputRef}
          id={`${id}-input`}
          className="search-input"
          type="search"
          role="combobox"
          autoComplete="off"
          spellCheck={false}
          placeholder="Search alerts, schedules, people, config…"
          aria-autocomplete="list"
          aria-expanded={open}
          aria-controls={`${id}-results`}
          aria-activedescendant={open && shown.length > 0 ? optionId(current) : undefined}
          aria-describedby={`${id}-shortcut`}
          value={text}
          onChange={(event) => {
            setText(event.target.value);
            setEnterFor(null);
            setActive(0);
            setClosed(false);
          }}
          onKeyDown={onKeyDown}
          onBlur={() => setEnterFor(null)}
          maxLength={200}
          {...{ [searchBoxAttribute]: "" }}
        />
        <kbd id={`${id}-shortcut`} className="search-shortcut">
          <span className="visually-hidden">Shortcut: </span>
          {shortcutLabel(navigator.userAgent)}
        </kbd>
      </div>
      <p className="visually-hidden" role="status">
        {said}
      </p>
      <div className="search-panel" hidden={!open}>
        {open && search.isError && <p className="search-note">{errorMessage(search.error)}</p>}
        {open && answer !== undefined && shown.length === 0 && <p className="search-note">Nothing found for “{answer.q}”.</p>}
        <div
          className="search-results"
          id={`${id}-results`}
          role="listbox"
          aria-label="Search results"
          aria-busy={!fresh}
          hidden={shown.length === 0}
        >
          {open &&
            groups.map((group) => (
              <ul key={group.kind} role="group" aria-labelledby={`${id}-${group.kind}`} className="search-group">
                <li id={`${id}-${group.kind}`} className="search-group-name" role="presentation">
                  {group.name}
                </li>
                {group.results.map((result) => {
                  index++;
                  const at = index;
                  return (
                    <li
                      key={`${result.kind} ${result.id}`}
                      id={optionId(at)}
                      role="option"
                      aria-selected={at === current}
                      className="search-option"
                      onMouseMove={() => setActive(at)}
                      // A press keeps the focus in the box until the click opens it.
                      onMouseDown={(event) => event.preventDefault()}
                      onClick={() => openResult(result)}
                    >
                      <span className="search-option-title">{result.title}</span>
                      {result.status !== null && <StatusBadge status={result.status} />}
                      {result.detail !== null && <span className="search-option-detail">{result.detail}</span>}
                    </li>
                  );
                })}
              </ul>
            ))}
        </div>
        {open && answer !== undefined && !answer.complete && (
          <p className="search-note">Some kinds took too long to search and are left out. Try more precise words.</p>
        )}
      </div>
    </div>
  );
}
