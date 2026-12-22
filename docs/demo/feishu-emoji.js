// Feishu reaction emoji_type values and artwork from the official reaction
// catalog: https://open.feishu.cn/document/server-docs/im-v1/message-reaction/emojis-introduce
(() => {
  "use strict";

  const CDN = "https://sf3-cn.feishucdn.com/obj/";
  const DEFAULT_KEY = "OnIt";
  const EMOJIS = [
    ["OnIt", "open-platform-opendoc/e01b24ed3d58ad17a3e9d6b94dc73e4b_nXfu7jkz2H.png"],
    ["OK", "lark-reaction-cn/emoji_ok_v2.png"],
    ["THUMBSUP", "lark-reaction-cn/emoji_thumbsup_v2.png"],
    ["THANKS", "lark-reaction-cn/emoji_thanks_v2.png"],
    ["MUSCLE", "lark-reaction-cn/emoji_fighton_v2.png"],
    ["FINGERHEART", "lark-reaction-cn/emoji_fingerheart_v2.png"],
    ["APPLAUSE", "lark-reaction-cn/emoji_applaud_v2.png"],
    ["FISTBUMP", "lark-reaction-cn/emoji_fistbump_v2.png"],
    ["JIAYI", "lark-reaction-cn/emoji_plusone.png"],
    ["DONE", "lark-reaction-cn/emoji_done.png"],
    ["SMILE", "lark-reaction-cn/emoji_smile.png"],
    ["BLUSH", "lark-reaction-cn/emoji_grin.png"],
    ["LAUGH", "lark-reaction-cn/emoji_laugh.png"],
    ["SMIRK", "lark-reaction-cn/emoji_smirk.png"],
    ["LOL", "lark-reaction-cn/emoji_lol.png"],
    ["FACEPALM", "lark-reaction-cn/emoji_facepalm.png"],
    ["LOVE", "lark-reaction-cn/emoji_love.png"],
    ["WINK", "lark-reaction-cn/emoji_wink.png"],
    ["PROUD", "lark-reaction-cn/emoji_proud.png"],
    ["WITTY", "lark-reaction-cn/emoji_witty.png"],
    ["SMART", "lark-reaction-cn/emoji_smart.png"],
    ["SCOWL", "lark-reaction-cn/emoji_scowl.png"],
    ["THINKING", "lark-reaction-cn/emoji_thinking.png"],
    ["SOB", "lark-reaction-cn/emoji_sob.png"],
    ["CRY", "lark-reaction-cn/emoji_cry.png"],
    ["ERROR", "lark-reaction-cn/emoji_errr.png"],
    ["NOSEPICK", "lark-reaction-cn/emoji_nosepick.png"],
    ["HAUGHTY", "lark-reaction-cn/emoji_irritated_v2.png"],
    ["SLAP", "lark-reaction-cn/emoji_slap.png"],
    ["SPITBLOOD", "lark-reaction-cn/emoji_spitblood.png"],
    ["TOASTED", "lark-reaction-cn/emoji_toasted.png"],
    ["GLANCE", "lark-reaction-cn/emoji_glance.png"],
    ["DULL", "lark-reaction-cn/emoji_dull.png"],
    ["INNOCENTSMILE", "lark-reaction-cn/emoji_innocentsmile.png"],
    ["JOYFUL", "lark-reaction-cn/emoji_joyful.png"],
    ["WOW", "lark-reaction-cn/emoji_wow.png"],
    ["TRICK", "lark-reaction-cn/emoji_trick.png"],
    ["YEAH", "lark-reaction-cn/emoji_yeah.png"],
    ["ENOUGH", "lark-reaction-cn/emoji_enough.png"],
    ["TEARS", "lark-reaction-cn/emoji_tears.png"],
    ["EMBARRASSED", "lark-reaction-cn/emoji_embarrassed.png"],
    ["KISS", "lark-reaction-cn/emoji_kiss.png"],
    ["SMOOCH", "lark-reaction-cn/emoji_smooch.png"],
    ["DROOL", "lark-reaction-cn/emoji_drool.png"],
    ["OBSESSED", "lark-reaction-cn/emoji_obsessed.png"],
    ["MONEY", "lark-reaction-cn/emoji_dollar.png"],
    ["TEASE", "lark-reaction-cn/emoji_tease.png"],
    ["SHOWOFF", "lark-reaction-cn/emoji_showoff.png"],
    ["COMFORT", "lark-reaction-cn/emoji_comfort.png"],
    ["CLAP", "lark-reaction-cn/emoji_clap.png"],
    ["PRAISE", "lark-reaction-cn/emoji_praise.png"],
    ["STRIVE", "lark-reaction-cn/emoji_strive.png"],
    ["XBLUSH", "lark-reaction-cn/emoji_blush.png"],
    ["SILENT", "lark-reaction-cn/emoji_silent.png"],
    ["WAVE", "lark-reaction-cn/emoji_wave.png"],
    ["WHAT", "lark-reaction-cn/emoji_what.png"],
    ["FROWN", "lark-reaction-cn/emoji_frown.png"],
    ["SHY", "lark-reaction-cn/emoji_shy.png"],
    ["DIZZY", "lark-reaction-cn/emoji_dizzy.png"],
    ["LOOKDOWN", "lark-reaction-cn/emoji_lookdown.png"],
    ["CHUCKLE", "lark-reaction-cn/emoji_chuckle.png"],
    ["WAIL", "lark-reaction-cn/emoji_wail.png"],
    ["CRAZY", "lark-reaction-cn/emoji_crazy.png"],
    ["WHIMPER", "lark-reaction-cn/emoji_whimper.png"],
    ["HUG", "lark-reaction-cn/emoji_hug.png"],
    ["BLUBBER", "lark-reaction-cn/emoji_blubber.png"],
    ["WRONGED", "lark-reaction-cn/emoji_wronged.png"],
    ["HUSKY", "lark-reaction-cn/emoji_husky.png"],
    ["SHHH", "lark-reaction-cn/emoji_shhh.png"],
    ["SMUG", "lark-reaction-cn/emoji_smug.png"],
    ["ANGRY", "lark-reaction-cn/emoji_angry.png"],
    ["HAMMER", "open-platform-opendoc/9f58ae35392bf5ef632ee1fc68aaaaa6_mLDLyug1S7.png"],
    ["SHOCKED", "lark-reaction-cn/emoji_shocked.png"],
    ["TERROR", "lark-reaction-cn/emoji_terror.png"],
    ["PETRIFIED", "lark-reaction-cn/emoji_petrified.png"],
    ["SKULL", "lark-reaction-cn/emoji_skull.png"],
    ["SWEAT", "lark-reaction-cn/emoji_sweat.png"],
    ["SPEECHLESS", "lark-reaction-cn/emoji_speechless.png"],
    ["SLEEP", "lark-reaction-cn/emoji_sleep.png"],
    ["DROWSY", "lark-reaction-cn/emoji_drowsy.png"],
    ["YAWN", "lark-reaction-cn/emoji_yawn.png"],
    ["SICK", "lark-reaction-cn/emoji_sick.png"],
    ["PUKE", "lark-reaction-cn/emoji_puke.png"],
    ["BETRAYED", "lark-reaction-cn/emoji_betrayed.png"],
    ["HEADSET", "lark-reaction-cn/emoji_headset_v3.png"],
    ["EatingFood", "lark-reaction-cn/emoji_eatingfood_v2.png"],
    ["MeMeMe", "lark-reaction-cn/emoji_mememe.png"],
    ["Sigh", "lark-reaction-cn/emoji_sigh.png"],
    ["Typing", "lark-reaction-cn/emoji_typing.png"],
    ["Lemon", "lark-reaction-cn/emoji_lemon_v2.png"],
    ["Get", "lark-reaction-cn/emoji_get_v3.png"],
    ["LGTM", "lark-reaction-cn/emoji_lgtm_v3.png"],
    ["OneSecond", "lark-reaction-cn/emoji_onesecond.png"],
    ["VRHeadset", "lark-reaction-cn/emoji_vrheadset_v1.png"],
    ["YouAreTheBest", "lark-reaction-cn/emoji_youarethebest.png"],
    ["SALUTE", "lark-reaction-cn/emoji_salute_v2.png"],
    ["SHAKE", "lark-reaction-cn/emoji_shake_v2.png"],
    ["HIGHFIVE", "lark-reaction-cn/emoji_highfive_v2.png"],
    ["UPPERLEFT", "lark-reaction-cn/emoji_click_v2.png"],
    ["ThumbsDown", "lark-reaction-cn/emoji_thumbsdown_v2.png"],
    ["SLIGHT", "lark-reaction-cn/emoji_slight.png"],
    ["TONGUE", "lark-reaction-cn/emoji_tongue.png"],
    ["EYESCLOSED", "lark-reaction-cn/emoji_eyesclosed.png"],
    ["RoarForYou", "lark-reaction-cn/emoji_roarforyou.png"],
    ["CALF", "lark-reaction-cn/emoji_calf.png"],
    ["BEAR", "lark-reaction-cn/emoji_bear.png"],
    ["BULL", "lark-reaction-cn/emoji_bull.png"],
    ["RAINBOWPUKE", "lark-reaction-cn/emoji_rainbowpuke_v2.png"],
    ["ROSE", "lark-reaction-cn/emoji_rose.png"],
    ["HEART", "lark-reaction-cn/emoji_heart.png"],
    ["PARTY", "lark-reaction-cn/emoji_party.png"],
    ["LIPS", "open-platform-opendoc/2e220353409b385bc596177d02dd215e_vzI98bHVC4.png"],
    ["BEER", "lark-reaction-cn/emoji_beer.png"],
    ["CAKE", "lark-reaction-cn/emoji_cake_v2.png"],
    ["GIFT", "lark-reaction-cn/emoji_gift_v3.png"],
    ["CUCUMBER", "lark-reaction-cn/emoji_cucumber_v3.png"],
    ["Drumstick", "lark-reaction-cn/emoji_drumstick.png"],
    ["Pepper", "lark-reaction-cn/emoji_pepper.png"],
    ["CANDIEDHAWS", "lark-reaction-cn/emoji_candiedhaws.png"],
    ["BubbleTea", "lark-reaction-cn/emoji_bubbletea.png"],
    ["Coffee", "lark-reaction-cn/emoji_coffee_v2.png"],
    ["Yes", "lark-reaction-cn/emoji_yes_v2.png"],
    ["No", "lark-reaction-cn/emoji_no_v3.png"],
    ["OKR", "lark-reaction-cn/emoji_okr.png"],
    ["CheckMark", "lark-reaction-cn/emoji_checkmark.png"],
    ["CrossMark", "lark-reaction-cn/emoji_crossmark.png"],
    ["MinusOne", "lark-reaction-cn/emoji_minusone_v4.png"],
    ["Hundred", "lark-reaction-cn/emoji_hundred.png"],
    ["AWESOMEN", "lark-reaction-cn/emoji_socool_v2.png"],
    ["Pin", "lark-reaction-cn/emoji_pin.png"],
    ["Alarm", "lark-reaction-cn/emoji_alarm.png"],
    ["Loudspeaker", "lark-reaction-cn/emoji_loudspeaker.png"],
    ["Trophy", "lark-reaction-cn/emoji_trophy.png"],
    ["Fire", "lark-reaction-cn/emoji_fire.png"],
    ["BOMB", "lark-reaction-cn/emoji_bomb.png"],
    ["Music", "lark-reaction-cn/emoji_music_v2.png"],
    ["XmasTree", "lark-reaction-cn/emoji_xmastree.png"],
    ["Snowman", "lark-reaction-cn/emoji_snowman.png"],
    ["XmasHat", "lark-reaction-cn/emoji_xmashat.png"],
    ["FIREWORKS", "lark-reaction-cn/emoji_fireworks_v2.png"],
    ["2022", "lark-reaction-cn/emoji_twentytwentytwo.png"],
    ["REDPACKET", "lark-reaction-cn/emoji_redpacket_v2.png"],
    ["FORTUNE", "open-platform-opendoc/147622203e2662bb52dd3579678e6d6a_tSa2ZaOgaS.png"],
    ["LUCK", "lark-reaction-cn/emoji_luck.png"],
    ["FIRECRACKER", "lark-reaction-cn/emoji_firecracker_v3.png"],
    ["StickyRiceBalls", "lark-reaction-cn/emoji_stickyriceballs.png"],
    ["HEARTBROKEN", "lark-reaction-cn/emoji_heartbroken.png"],
    ["POOP", "lark-reaction-cn/emoji_poop.png"],
    ["StatusFlashOfInspiration", "lark-reaction-cn/emoji_statusflashofInspiration.png"],
    ["18X", "lark-reaction-cn/emoji_eighteen.png"],
    ["CLEAVER", "open-platform-opendoc/d920620f7b7a30fd2bf6cd565eae1d0a_I67ZCFoRsS.png"],
    ["Soccer", "lark-reaction-cn/emoji_soccer_v3.png"],
    ["Basketball", "lark-reaction-cn/emoji_basketball_v3.png"],
    ["GeneralDoNotDisturb", "open-platform-opendoc/742f3142e94afcd1cc4f4764d7c3174d_Xy8YMH6pha.png"],
    ["Status_PrivateMessage", "lark-reaction-cn/emoji_status_privatemessage.png"],
    ["GeneralInMeetingBusy", "lark-reaction-cn/emoji_generalInmeetingbusy_v2.png"],
    ["StatusReading", "lark-reaction-cn/emoji_statusreading.png"],
    ["StatusInFlight", "lark-reaction-cn/emoji_statusinflight.png"],
    ["GeneralBusinessTrip", "lark-reaction-cn/emoji_generalbusinesstrip_v2.png"],
    ["GeneralWorkFromHome", "lark-reaction-cn/emoji_generalworkfromhome.png"],
    ["StatusEnjoyLife", "lark-reaction-cn/emoji_statusenjoylife.png"],
    ["GeneralTravellingCar", "lark-reaction-cn/emoji_generaltravellingcar.png"],
    ["StatusBus", "lark-reaction-cn/emoji_statusbus.png"],
    ["GeneralSun", "lark-reaction-cn/emoji_generalsun.png"],
    ["GeneralMoonRest", "lark-reaction-cn/emoji_generalmoonrest_v2.png"],
    ["MoonRabbit", "open-platform-opendoc/dbfb263893cdc014f73685851b1352be_mBFyIx7ApY.png"],
    ["Mooncake", "open-platform-opendoc/87bc24c03541a1ced9dddfb24fdb1865_D716318HXN.png"],
    ["JubilantRabbit", "open-platform-opendoc/45497d37d491c959a29a552c89b4d887_9YCTU0usnA.png"],
    ["TV", "open-platform-opendoc/ab217b43ca7d0495cf46519271ffe7d6_S7JYKcnKVZ.png"],
    ["Movie", "open-platform-opendoc/b332964ff17528489d91d0760a2a4ed8_kxPGKVx0qY.png"],
    ["Pumpkin", "open-platform-opendoc/fa192c5f1bc49b4f51de7580a605af7a_2yFMrKG9ou.png"],
    ["BeamingFace", "open-platform-opendoc/92daa29e246314a382ae764dfc87f641_BqicyGCojS.png"],
    ["Delighted", "open-platform-opendoc/a9fe96121ba5e39b68a9fd3993f80b01_M8cfYKkM9U.png"],
    ["ColdSweat", "open-platform-opendoc/06985ef8af8d8b8b4219e690bd4e989e_mTUTPYP5dY.png"],
    ["FullMoonFace", "open-platform-opendoc/81e0b36d0fb3a9fcd9dec713e9750c1b_ciYC93YonW.png"],
    ["Partying", "open-platform-opendoc/9cfb7be26a970caae6d774498474988f_sQ3pgWOu31.png"],
    ["GoGoGo", "open-platform-opendoc/0a6df90764cd0d3f01d85bca6c814fb7_tvwAnSsTJS.png"],
    ["ThanksFace", "open-platform-opendoc/a912450d9e0f85ad9455b3197634ee14_k46oc6Ok7K.png"],
    ["SaluteFace", "open-platform-opendoc/c16a76d4e345b0d098bbf39eb1a1eb59_QA6zdwvDqi.png"],
    ["Shrug", "open-platform-opendoc/756651e468c367877deb996502e14408_QkZKDz5o5T.png"],
    ["ClownFace", "open-platform-opendoc/860a4e71696cdcde0e218565ef5bf3b1_lOjQS7FSKS.png"],
    ["HappyDragon", "open-platform-opendoc/e8f7bab6f3609283a80c8f15d83f5580_gL6Cwjsqnu.png"],
  ];
  const byKey = new Map(EMOJIS.map(([key, path]) => [key, path]));
  const imageURL = (key) => byKey.has(key) ? CDN + byKey.get(key) : "";

  function field({ value, esc, chevron, label, hint, gridLabel, name = "working_reaction" }) {
    const requested = String(value || DEFAULT_KEY);
    const selected = byKey.has(requested) ? requested : DEFAULT_KEY;
    const src = imageURL(selected);
    const choices = EMOJIS.map(([key]) => {
      const on = key === selected;
      return `<button type="button" class="emoji-choice" data-emoji-key="${esc(key)}" data-tip="${esc(key)}" aria-label="${esc(key)}" aria-pressed="${on}" tabindex="${on ? 0 : -1}"><img src="${esc(imageURL(key))}" alt="" width="24" height="24" loading="lazy" decoding="async"></button>`;
    }).join("");
    return `<div class="reaction-setting span2" data-emoji-field role="group" aria-label="${esc(label)}">
      <span class="reaction-title">${esc(label)}</span>
      <details class="emoji-picker" data-emoji-picker>
        <summary class="emoji-current" title="${esc(selected)}">${src ? `<img data-emoji-current-img src="${esc(src)}" alt="" width="22" height="22">` : ""}<span data-emoji-current-key>${esc(selected)}</span>${chevron}</summary>
        <div class="emoji-menu"><div class="emoji-grid" data-emoji-grid role="group" aria-label="${esc(gridLabel)}">${choices}</div></div>
      </details>
      ${hint ? `<small class="reaction-hint">${esc(hint)}</small>` : ""}
      <input type="hidden" name="${esc(name)}" value="${esc(selected)}">
    </div>`;
  }

  function choose(button, key) {
    const picker = button.closest("[data-emoji-picker]");
    const field = button.closest("[data-emoji-field]");
    if (!picker || !field) return;
    const input = field.querySelector('input[type="hidden"]');
    input.value = key;
    field.querySelectorAll("[data-emoji-key]").forEach((el) => {
      const on = el.dataset.emojiKey === key;
      el.setAttribute("aria-pressed", String(on));
      el.tabIndex = on ? 0 : -1;
    });
    const summary = picker.querySelector("summary");
    let img = summary.querySelector("[data-emoji-current-img]");
    if (!img) {
      img = document.createElement("img");
      img.dataset.emojiCurrentImg = "";
      img.width = 22;
      img.height = 22;
      img.alt = "";
      summary.prepend(img);
    }
    img.src = imageURL(key);
    const keyText = summary.querySelector("[data-emoji-current-key]");
    keyText.textContent = key;
    summary.title = key;
    picker.open = false;
    summary.focus({ preventScroll: true });
    input.dispatchEvent(new Event("change", { bubbles: true }));
  }

  document.addEventListener("toggle", (event) => {
    const picker = event.target;
    if (!picker.matches?.("[data-emoji-picker]") || !picker.open) return;
    requestAnimationFrame(() => {
      const grid = picker.querySelector("[data-emoji-grid]");
      const selected = picker.querySelector('[data-emoji-key][aria-pressed="true"]');
      if (!grid || !selected) return;
      const gridRect = grid.getBoundingClientRect();
      const selectedRect = selected.getBoundingClientRect();
      grid.scrollTop += selectedRect.top - gridRect.top - 4;
    });
  }, true);

  document.addEventListener("click", (event) => {
    const choice = event.target.closest?.("[data-emoji-key]");
    if (choice) {
      choose(choice, choice.dataset.emojiKey);
      return;
    }
    for (const picker of document.querySelectorAll("[data-emoji-picker][open]")) {
      if (!picker.contains(event.target)) picker.open = false;
    }
  });

  document.addEventListener("keydown", (event) => {
    const choice = event.target.closest?.("[data-emoji-key]");
    if (choice && ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) {
      const grid = choice.closest("[data-emoji-grid]");
      const buttons = [...grid.querySelectorAll("[data-emoji-key]")];
      const index = buttons.indexOf(choice);
      const columns = Math.max(1, getComputedStyle(grid).gridTemplateColumns.split(" ").length);
      let next = index;
      if (event.key === "ArrowLeft") next = Math.max(0, index - 1);
      if (event.key === "ArrowRight") next = Math.min(buttons.length - 1, index + 1);
      if (event.key === "ArrowUp") next = Math.max(0, index - columns);
      if (event.key === "ArrowDown") next = Math.min(buttons.length - 1, index + columns);
      if (event.key === "Home") next = 0;
      if (event.key === "End") next = buttons.length - 1;
      event.preventDefault();
      buttons.forEach((el) => { el.tabIndex = -1; });
      buttons[next].tabIndex = 0;
      buttons[next].focus();
      return;
    }
    if (event.key === "Escape") {
      const picker = event.target.closest?.("[data-emoji-picker][open]");
      if (picker) {
        picker.open = false;
        picker.querySelector("summary").focus();
      }
    }
  });

  window.duomuFeishuEmoji = { defaultKey: DEFAULT_KEY, count: EMOJIS.length, imageURL, field };
})();
