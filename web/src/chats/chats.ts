// The chats chunk (loaded by src/chat/lazyChats.ts): the navigation menu,
// switching chats (from the menu, @session chips and links), and a chat's
// banner and composer, with their CSS.

import "./chats.css";
import { installMenu } from "./menu";
import { watchClosed } from "./switch";

export { ChatComposer } from "./ChatBanner";
export { chatTitle, knownClosed, refreshInfo } from "./info";
export { NavMenu } from "./NavMenu";
export { openRef, switchChat } from "./switch";

installMenu();
watchClosed();
