// The chats chunk (loaded by src/chat/lazyChats.ts): the navigation menu,
// switching chats (from the menu, @session chips and links), a chat's
// title line and composer, and a New chat, with their CSS.

import "./chats.css";
import { installMenu } from "./menu";
import { watchTitles } from "./newChat";
import { watchClosed } from "./switch";

export { ChatComposer, ChatTitle } from "./ChatBanner";
export { chatTitle, knownClosed, refreshInfo } from "./info";
export { NavMenu } from "./NavMenu";
export { NewChat } from "./newChat";
export { newChat, newChatFor, openRef, startNewChat, switchChat } from "./switch";

installMenu();
watchClosed();
watchTitles();
