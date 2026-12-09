// The chats chunk (loaded by src/chat/lazyChats.ts): the navigation menu,
// switching chats, and a chat's banner and composer, with their CSS.

import "./chats.css";
import { installMenu } from "./menu";
import { watchClosed } from "./switch";

export { ChatComposer } from "./ChatBanner";
export { chatTitle } from "./info";
export { NavMenu } from "./NavMenu";
export { chatsShown, switchChat } from "./switch";

installMenu();
watchClosed();
