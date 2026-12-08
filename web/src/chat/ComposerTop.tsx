// What sits above the composer, from the cards chunk: the offer to turn on
// notifications, then the up next tray.

import { PushBanner } from "../push/PushBanner";
import { UpNextTray } from "./UpNextTray";

export function ComposerTop({ agentId, agentName, online }: { agentId: string; agentName: string; online: boolean }) {
  return (
    <>
      <PushBanner agentId={agentId} agentName={agentName} />
      <UpNextTray agentId={agentId} online={online} />
    </>
  );
}
