// The floating header: the bot's face (or picture) and name, centered over the
// top of the conversation, which scrolls underneath it. The face is alive: it
// blinks and glances around, looks up while the bot is thinking and bobs
// while it types. A small dot on it says whether we're connected (steady),
// connecting (pulsing) or offline (grey, with a word under the name).

import type { Ref } from "preact";
import type { ConnectionState } from "../store/chat";
import type { Look } from "./look";

export type Mood = "idle" | "thinking" | "typing";

/** The bot's mood from its status line. */
export function moodOf(status: string): Mood {
  if (status === "") return "idle";
  return status === "Typing…" ? "typing" : "thinking";
}

export function BotFace({ mood, picture }: { mood: Mood; picture: string }) {
  if (picture) {
    return <img class={`face face-photo is-${mood}`} src={picture} alt="" draggable={false} />;
  }
  return (
    <svg class={`face is-${mood}`} viewBox="0 0 40 40" aria-hidden="true">
      <defs>
        <radialGradient id="face-light" cx="0.3" cy="0.22" r="0.85">
          <stop offset="0" stop-color="#fff" stop-opacity="0.45" />
          <stop offset="0.55" stop-color="#fff" stop-opacity="0" />
          <stop offset="1" stop-color="#000" stop-opacity="0.18" />
        </radialGradient>
      </defs>
      <rect class="face-body" x="1" y="1" width="38" height="38" rx="13" />
      <rect class="face-shade" x="1" y="1" width="38" height="38" rx="13" fill="url(#face-light)" />
      <g class="face-eyes">
        <g class="face-blink">
          <circle cx="14.5" cy="19" r="3.1" />
          <circle cx="25.5" cy="19" r="3.1" />
          <circle class="face-glint" cx="15.4" cy="18" r="1" />
          <circle class="face-glint" cx="26.4" cy="18" r="1" />
        </g>
      </g>
    </svg>
  );
}

const CONNECTION_WORD: Record<ConnectionState, string> = {
  online: "",
  connecting: "Connecting…",
  offline: "Offline",
};

export interface HeaderProps {
  look: Look;
  status: string;
  connection: ConnectionState;
  innerRef?: Ref<HTMLElement>;
}

export function Header({ look, status, connection, innerRef }: HeaderProps) {
  const mood = connection === "online" ? moodOf(status) : "idle";
  const word = CONNECTION_WORD[connection];
  return (
    <header class={`header is-${connection}`} ref={innerRef}>
      <div class="header-face">
        <BotFace mood={mood} picture={look.avatar} />
        <span
          class="header-dot"
          role="img"
          aria-label={connection === "online" ? "Connected" : word}
          title={connection === "online" ? "Connected" : word}
        />
      </div>
      <h1 class="title">{look.title}</h1>
      <div class="status" aria-live="polite">
        {word}
      </div>
    </header>
  );
}
