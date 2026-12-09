// The floating header: the bot's face (or picture) and name, centered over the
// top of the conversation, which scrolls underneath it. The face is alive: it
// blinks and glances around, looks up while the bot is thinking and bobs
// while it types. A small dot on it says whether we're connected (steady),
// connecting (pulsing) or offline (grey, with a word under the name). When
// something needs you or runs, a pill under the name says so and opens
// Activity. The burger at the left opens the navigation menu.

import type { ComponentChildren, Ref } from "preact";
import { useId } from "preact/hooks";
import { menuOpen, type ConnectionState } from "../store/chat";
import type { Attention } from "./attention";
import type { Look } from "./look";

export type Mood = "idle" | "thinking" | "typing";

/** The bot's mood from its status line. */
export function moodOf(status: string): Mood {
  if (status === "") return "idle";
  return status === "Typing…" ? "typing" : "thinking";
}

/** Face shapes (names shared with Hermes Desktop). */
export const SHAPES = ["squircle", "circle", "pill", "hexagon", "cloud", "drop"] as const;
export type Shape = (typeof SHAPES)[number];

const isShape = (s: string): s is Shape => (SHAPES as readonly string[]).includes(s);

/** The shape's outline in a 40×40 box, filled with `fill`. */
function ShapePath({ shape, fill }: { shape: Shape; fill: string }) {
  switch (shape) {
    case "circle":
      return <circle cx="20" cy="20" r="19" fill={fill} />;
    case "pill":
      return <rect x="1" y="6" width="38" height="28" rx="14" fill={fill} />;
    case "hexagon":
      return (
        <polygon
          points="20,3 35,11.5 35,28.5 20,37 5,28.5 5,11.5"
          fill={fill}
          stroke={fill}
          stroke-width="5"
          stroke-linejoin="round"
        />
      );
    case "cloud":
      return (
        <g fill={fill}>
          <circle cx="12" cy="15" r="9" />
          <circle cx="28" cy="15" r="9" />
          <circle cx="11" cy="26" r="9" />
          <circle cx="29" cy="26" r="9" />
          <circle cx="20" cy="20" r="12" />
          <circle cx="20" cy="9.5" r="8" />
          <circle cx="20" cy="31" r="8" />
        </g>
      );
    case "drop":
      return <path d="M20 1.5C27 10 36 17.5 36 25.5a16 16 0 0 1-32 0C4 17.5 13 10 20 1.5Z" fill={fill} />;
    default:
      return <rect x="1" y="1" width="38" height="38" rx="13" fill={fill} />;
  }
}

/** Where the eyes sit (their center line), per shape. */
const EYES_Y: Partial<Record<Shape, number>> = { drop: 25, cloud: 20.5 };

export interface BotFaceProps {
  mood: Mood;
  picture: string;
  /** Face shape; unknown or "" draws the default squircle. */
  shape?: string;
  /** Fill color; defaults to the app's tint. */
  color?: string;
}

export function BotFace({ mood, picture, shape = "", color }: BotFaceProps) {
  const id = useId();
  if (picture) {
    return <img class={`face face-photo is-${mood}`} src={picture} alt="" draggable={false} />;
  }
  const sh: Shape = isShape(shape) ? shape : "squircle";
  const ey = EYES_Y[sh] ?? 19;
  const light = `face-light-${id}`;
  const mask = `face-mask-${id}`;
  return (
    <svg
      class={`face is-${mood}`}
      viewBox="0 0 40 40"
      aria-hidden="true"
      style={color ? { "--face-color": color } : undefined}
    >
      <defs>
        <radialGradient id={light} cx="0.3" cy="0.22" r="0.85">
          <stop offset="0" stop-color="#fff" stop-opacity="0.45" />
          <stop offset="0.55" stop-color="#fff" stop-opacity="0" />
          <stop offset="1" stop-color="#000" stop-opacity="0.18" />
        </radialGradient>
        <mask id={mask}>
          <ShapePath shape={sh} fill="#fff" />
        </mask>
      </defs>
      <g class="face-body">
        <ShapePath shape={sh} fill="currentColor" />
      </g>
      <rect class="face-shade" width="40" height="40" fill={`url(#${light})`} mask={`url(#${mask})`} />
      <g class="face-eyes" style={{ transformOrigin: `20px ${ey}px` }}>
        <g class="face-blink" style={{ transformOrigin: `20px ${ey}px` }}>
          <circle cx="14.5" cy={ey} r="3.1" />
          <circle cx="25.5" cy={ey} r="3.1" />
          <circle class="face-glint" cx="15.4" cy={ey - 1} r="1" />
          <circle class="face-glint" cx="26.4" cy={ey - 1} r="1" />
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
  /** Tapping the face or name (opens the bot's settings). */
  onOpen?: () => void;
  /** Hide the connection word (something else explains it, e.g. a server update). */
  hideStatus?: boolean;
  /** Open prompts and live tasks, for the Activity pill. */
  attention?: Attention;
  /** Tapping the Activity pill. */
  onActivity?: () => void;
  /** Shown under the name (the update notice). */
  children?: ComponentChildren;
}

/** The Activity pill's words: what needs you comes first; nothing shows when idle. */
function pillText(a: Attention | undefined): string {
  if (!a) return "";
  if (a.needsYou > 0) return `${a.needsYou} ${a.needsYou === 1 ? "needs" : "need"} you`;
  return a.running > 0 ? `${a.running} running` : "";
}

export function Header({ look, status, connection, innerRef, onOpen, hideStatus, attention, onActivity, children }: HeaderProps) {
  const mood = connection === "online" ? moodOf(status) : "idle";
  const word = hideStatus ? "" : CONNECTION_WORD[connection];
  const pill = pillText(attention);
  return (
    <header class={`header is-${connection}`} data-connection={connection} ref={innerRef}>
      {/* The navigation menu (its slot and chunk: ChatView). */}
      <button
        type="button"
        class="header-menu"
        aria-label="Menu"
        aria-expanded={menuOpen.value}
        onClick={() => (menuOpen.value = !menuOpen.value)}
      />
      <button type="button" class="header-face" onClick={onOpen} aria-label={`${look.title} settings`}>
        <BotFace mood={mood} picture={look.avatar} shape={look.shape} />
        <span
          class="header-dot"
          role="img"
          aria-label={connection === "online" ? "Connected" : CONNECTION_WORD[connection]}
          title={connection === "online" ? "Connected" : CONNECTION_WORD[connection]}
        />
      </button>
      <h1 class="title" onClick={onOpen}>
        {look.title}
      </h1>
      <div class="status" aria-live="polite">
        {word}
      </div>
      {children}
      {pill && (
        <button
          type="button"
          class={`activity-pill${attention!.needsYou > 0 ? " is-needs-you" : ""}`}
          onClick={onActivity}
          aria-label={`${pill}. Open Activity`}
        >
          {pill}
        </button>
      )}
    </header>
  );
}
