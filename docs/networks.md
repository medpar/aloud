<!-- Made by "make docs" from the adapters. Do not edit it here. -->

# Connect a network

Open **Accounts** and choose the network under **Add an account**. Vocero shows the same steps you find here, with your own addresses filled in.

Most networks want you to create a developer app of your own. It is free, you do it once, and it means that nobody stands between you and the network. Bluesky, Mastodon, Telegram, Discord and Slack need no app and connect in a minute or two, so they are a good place to start.

**Public address.** Some networks download your pictures from your server or call it when something happens. They need `VOCERO_URL` to be a public HTTPS address. [Run it on a server](deploy.md) shows how.

**Keys as variables.** You can enter the app keys in Vocero, where they are stored encrypted, or set them as environment variables. Variables win.

## What each network allows

| Network | Comments | Private messages | Results | Edit | Delete | Public address |
| --- | --- | --- | --- | --- | --- | --- |
| [X](#x) | Yes | Yes | Yes | No | Yes | Not needed |
| [Instagram](#instagram) | Yes | Yes | Yes | No | No | Needed |
| [Facebook](#facebook) | Yes | Yes | Yes | Yes | Yes | Not needed |
| [Threads](#threads) | Yes | No | Yes | No | Yes | Needed |
| [LinkedIn](#linkedin) | Yes | No | Yes | Yes | Yes | Not needed |
| [TikTok](#tiktok) | No | No | Yes | No | No | Needed |
| [YouTube](#youtube) | Yes | No | Yes | Yes | Yes | Not needed |
| [Pinterest](#pinterest) | No | No | Yes | Yes | Yes | Not needed |
| [Bluesky](#bluesky) | Yes | Yes | Yes | Yes | Yes | Not needed |
| [Mastodon](#mastodon) | Yes | Yes | Yes | Yes | Yes | Not needed |
| [Google Business Profile](#google-business-profile) | Reviews | No | Account only | Yes | Yes | Needed |
| [Telegram](#telegram) | Yes | Yes | Account only | Yes | Yes | Not needed |
| [Discord](#discord) | Yes | No | Yes | Yes | Yes | Not needed |
| [Slack](#slack) | Yes | No | Yes | Yes | Yes | Not needed |

## X

1. Open console.x.com, sign in with X and accept the developer agreement.
2. Create an app under Apps, then open its user authentication settings.
3. Choose Read and write and Direct message as permissions, and Web App, Automated App or Bot as the type of app.
4. Enter `https://your-address/connect/callback` as the callback URL and your site as the website URL.
5. Copy the OAuth 2.0 client ID and client secret into Vocero.
6. Buy credits under Billing, because X charges for every request.

The link: [console.x.com](https://console.x.com)

- The official API charges $0.015 per post and $0.20 per post that contains a link. A thread pays for each of its posts.
- Reading also costs money: $0.001 for each of your own posts and mentions when the account owns the developer app, $0.005 when it does not, and $0.010 for each private message and each person who wrote. X charges for the same thing once per day.
- Through Buffer posting is free. Its free plan allows 3 channels and 1,000 API requests per channel every 30 days, and one post uses about three. Comments, private messages, polls and deleting are not available that way.
- Buffer's API terms forbid automated queries and services similar to Buffer, so Buffer could close the account you use for this. The official API is the safe choice.
- X removed likes, follows and quote posts from pay-per-use apps in April 2026.
- Pay-per-use apps can only reply to people who mentioned or quoted the account. Threads and replies to your own posts are not affected.
- X accepts one cashtag ($SYMBOL) per post from pay-per-use apps.
- From January 1, 2027 X encrypts private chats between accounts that use X Chat, and those messages cannot be read or sent in Vocero.
- X Premium accounts can write up to 25,000 characters. Reconnect the account after you subscribe or cancel.

Variables: `VOCERO_X_CLIENT_ID`, `VOCERO_X_CLIENT_SECRET`, `VOCERO_X_OWNER`

## Instagram

1. In the Instagram app, switch the account to a professional account (Business or Creator) and turn on Allow access to messages.
2. Open the Meta developer page, click Create app, choose the use case Manage messaging and content on Instagram, and connect the app to a business portfolio.
3. In the app, open Use cases, click Customize on that use case and choose API setup with Unified login.
4. Under Configure your app, click Create new configuration, then Edit permissions: add instagram_manage_insights and remove ads_management and ads_read.
5. Check in the preview that the access token never expires, then click Use this configuration.
6. Enter this redirect URL and save: `https://your-address/connect/callback`
7. Copy the number after config_id= in the login URL into Configuration ID in Vocero.
8. Under Generate access tokens, click Add account for every Instagram account you will connect, and accept the invitation on instagram.com under Settings, Website permissions, Apps and websites, Tester invites.
9. Copy the App ID and App secret from App settings, Basic into the fields in Vocero, then connect the account.
10. Optional, for instant comments and messages: under Configure webhooks enter `https://your-address/hooks/instagram` and the verify token shown in Vocero, subscribe to comments and messages, then publish the app.

The link: [developers.facebook.com/apps](https://developers.facebook.com/apps/)

- Free. Accounts you own or manage need no App Review. Connecting accounts of other people needs App Review and business verification.
- If API setup with Unified login is missing, connect the app to a business portfolio. Meta wants that portfolio to be a different one from the portfolio that owns the Instagram account.
- An older app that already has API setup with Instagram login keeps working: use its Instagram app ID and secret and leave Configuration ID empty.
- Instagram downloads the media from this server, so posts need a public HTTPS address.
- Instagram limits how many posts an account can publish through the API in 24 hours. Its documentation says 100 in one place and 50 in another, so Vocero asks for the current limit before each post.
- The API cannot delete posts or like comments.
- You can answer a message for 24 hours after the person last wrote, and send one private reply to a comment within 7 days.
- Instant comments need an app with Advanced Access, which means App Review. Without it Vocero checks for comments regularly.

Variables: `VOCERO_INSTAGRAM_CLIENT_ID`, `VOCERO_INSTAGRAM_CLIENT_SECRET`, `VOCERO_INSTAGRAM_CONFIG_ID`, `VOCERO_INSTAGRAM_APP_SECRET`

## Facebook

1. Open the Meta developer page, click Create app and choose the use case Manage everything on your Page.
2. Open Use cases, click Customize on that use case and add pages_read_engagement, pages_manage_metadata, pages_manage_posts, pages_read_user_content, pages_manage_engagement, pages_messaging, read_insights.
3. Open Facebook Login for Business, Settings, add this redirect URI and save: `https://your-address/connect/callback`
4. Copy the App ID and App secret from App settings, Basic into the fields in Vocero.
5. Connect the account and select every Page you want to use.
6. In App settings, Basic add a privacy policy URL, a data deletion URL and an icon, then open Publish and publish the app. Until then only people with a role in the app see your posts.
7. Optional, for instant comments and messages: open Webhooks, choose Page, enter `https://your-address/hooks/facebook` and the verify token shown in Vocero, subscribe to feed, messages and message_echoes.

The link: [developers.facebook.com/apps](https://developers.facebook.com/apps/)

- Free. Only Pages work: Meta has no API for posting to personal profiles or groups.
- Pages you manage need no App Review. Without it, Facebook may hide the names and messages of people who have no role in your app.
- Posts made while the app is in development mode are only visible to people with a role in the app. Publish the app to make them public.
- Facebook allows 30 reels through apps in 24 hours. A reel lasts 3 to 90 seconds and a story video up to 60.
- Facebook reports views and reach of a Page with at least 100 followers. It no longer lets apps read reviews.
- You can answer a message for 24 hours after the person last wrote, and send one private reply to a comment within 7 days.
- Only posts made with this app can be edited in Vocero.

Variables: `VOCERO_FACEBOOK_CLIENT_ID`, `VOCERO_FACEBOOK_CLIENT_SECRET`

## Threads

1. Open the Meta developer page, click Create app and choose the use case Access the Threads API.
2. Open Use cases, click Customize on that use case and add threads_content_publish, threads_delete, threads_read_replies, threads_manage_replies, threads_manage_mentions, threads_manage_insights.
3. In the settings of the use case add this redirect URI, use it for the deauthorize and data deletion URLs too, and save: `https://your-address/connect/callback`
4. Copy the Threads app ID and Threads app secret from that page into the fields in Vocero.
5. Click Add or Remove Threads Testers, then Add People, choose Threads Tester and enter the username of every account you will connect.
6. Accept the invitation on threads.com under Settings, Account, Website permissions, then connect the account.
7. Optional, for instant replies: in the webhooks of the use case enter `https://your-address/hooks/threads` and the verify token shown in Vocero, subscribe to replies and mentions, publish the app, and enter the Meta app secret into Vocero.

The link: [developers.facebook.com/apps](https://developers.facebook.com/apps/)

- Free. Accounts added as Threads testers need no App Review. Connecting accounts of other people does.
- Threads downloads the media from this server, so posts with media need a public HTTPS address.
- An account can publish 250 posts and 1,000 replies through apps in 24 hours, and delete 100.
- An emoji uses several of the 500 characters, because Threads counts its bytes.
- From March 22, 2027 only public profiles of people over 18 can use the Threads API. Until then a private profile has to be connected again every 90 days.
- Without App Review only mentions by testers of your app are visible.

Variables: `VOCERO_THREADS_CLIENT_ID`, `VOCERO_THREADS_CLIENT_SECRET`, `VOCERO_THREADS_APP_SECRET`

## LinkedIn

1. Create an app at linkedin.com/developers/apps. It needs a LinkedIn Page, and any Page you manage is fine.
2. On the Products tab add Share on LinkedIn and Sign In with LinkedIn using OpenID Connect. Both are granted at once.
3. On the Auth tab add `https://your-address/connect/callback` as an authorized redirect URL.
4. Copy the client ID and the primary client secret from the Auth tab into Vocero.
5. For Pages, comments and statistics create a second app, request only the Community Management API on it and use that app in Vocero.
6. LinkedIn reviews that request. It asks for a registered business with a verified email, a website and a privacy policy, and a Page admin must verify the app.
7. If your app already has the Advertising API, it can connect Pages too. Choose it in Vocero as the product.

The link: [www.linkedin.com/developers/apps](https://www.linkedin.com/developers/apps)

- With Share on LinkedIn you can publish to your own profile. LinkedIn does not let these apps publish to Pages or read comments and statistics, and it may refuse their first comments.
- The Community Management API starts in a development tier with 100 requests per member and 500 per app each day, and reading comments and statistics counts too. The full tier needs a second review.
- LinkedIn access lasts 60 days. Only apps that LinkedIn approved for refresh tokens renew it, so with other apps you reconnect every two months.
- LinkedIn does not add a preview to links in the text. Fill in Link card to show one.
- To mention someone write `@[Name](urn:li:organization:123)`, with the name exactly as it is on LinkedIn.
- LinkedIn does not let apps read the comments on personal profiles.
- LinkedIn's terms allow storing other people's comments for 48 hours and their names for 24 hours.

Variables: `VOCERO_LINKEDIN_CLIENT_ID`, `VOCERO_LINKEDIN_CLIENT_SECRET`, `VOCERO_LINKEDIN_PRODUCT`

## TikTok

1. Open developers.tiktok.com, log in, and choose Manage apps, then Connect an app.
2. Add the Login Kit product, turn on Web, and enter this redirect URI: `https://your-address/connect/callback`
3. Add the Content Posting API product and turn on Direct Post.
4. Under Scopes, add user.info.profile, user.info.stats, video.list, video.publish and video.upload.
5. For photo posts, open URL properties and verify the address of this Vocero server.
6. Create a sandbox and add your TikTok account as a target user to try it, or submit the app for review.
7. Copy the client key and client secret into Vocero.

The link: [developers.tiktok.com/apps](https://developers.tiktok.com/apps/)

- Until TikTok audits your app, direct posts are only visible to you, the TikTok account must be private when posting, and at most 5 accounts can post per day.
- TikTok's rules say that apps made only for yourself or your team do not pass the audit. Draft mode does not need it: Vocero sends the media and you press Post in the TikTok app.
- In draft mode TikTok does not accept a caption for videos, and it holds at most 5 unfinished drafts per 24 hours.
- TikTok allows about 15 direct posts per account per day, counted across every app you use.
- TikTok downloads photos from your server, so photo posts need a public HTTPS address that you verified in the TikTok developer portal. Videos are uploaded and do not.
- By publishing in Vocero you agree to TikTok's Music Usage Confirmation, and for paid partnerships to its Branded Content Policy.
- TikTok gives apps no access to comments or messages, and no way to delete or edit a post.

Variables: `VOCERO_TIKTOK_CLIENT_ID`, `VOCERO_TIKTOK_CLIENT_SECRET`, `VOCERO_TIKTOK_SCOPES`

## YouTube

1. Open the Google Cloud console, create a project, and enable the YouTube Data API v3 in it.
2. Open Google Auth Platform, choose Get started, and enter an app name and your email address.
3. Choose the Personal audience if only your own Google account will connect, or External for any other account.
4. Under Data access, add the scope https://www.googleapis.com/auth/youtube.force-ssl
5. Under Clients, create a client of type Web application with this redirect URI: `https://your-address/connect/callback`
6. If you chose External, open Audience and publish the app, so connections do not end after 7 days.
7. Copy the client ID and client secret into Vocero.

The link: [console.cloud.google.com/auth/clients](https://console.cloud.google.com/auth/clients)

- The API is free. A Google Cloud project can upload 100 videos per day, plus 10,000 units per day for everything else. Both start over at midnight Pacific time.
- A thumbnail, a playlist, a first comment, a reply, an edit and a deletion cost 50 units each. Most reads cost 1.
- Since November 2, 2026, videos uploaded through apps that Google has not audited can be public. Older advice says they are locked as private.
- While the audience of your Google app is External and its publishing status is Testing, Google ends every connection after 7 days. Choose the Personal audience if you only connect your own Google account, or publish the app.
- An External app that Google has not verified shows a warning screen when connecting and accepts at most 100 people.
- The channel must be verified by phone for videos over 15 minutes and for custom thumbnails.
- Hiding a comment moves it to "held for review". Deleting someone else's comment rejects it for good.
- A like made through the API is saved in your account but does not change the public like count.

Variables: `VOCERO_YOUTUBE_CLIENT_ID`, `VOCERO_YOUTUBE_CLIENT_SECRET`

## Pinterest

1. Log in to Pinterest with a business account and open My apps at developers.pinterest.com.
2. Choose Connect app and fill in the form. The app name cannot contain the word Pinterest.
3. Wait for the email that approves trial access.
4. Open Manage, then Configure, and add this redirect URI exactly as shown: `https://your-address/connect/callback`
5. Copy the app ID and app secret key into Vocero.
6. Choose Upgrade in My apps to ask for standard access, which real Pins need.

The link: [developers.pinterest.com/apps](https://developers.pinterest.com/apps/)

- The API is free. New apps get trial access: only you see their Pins, which are made in Pinterest's sandbox, and the app can make 1,000 requests per day.
- Standard access needs a review with a privacy policy and a video that shows how an account connects, even if you are the only user.
- The sandbox does not support video Pins or account statistics.
- Pinterest lets only some apps edit published Pins. The others can delete a Pin and make it again.
- Pinterest reports how many comments a Pin has, but gives apps no access to the comments or to messages.

Variables: `VOCERO_PINTEREST_CLIENT_ID`, `VOCERO_PINTEREST_CLIENT_SECRET`, `VOCERO_PINTEREST_SANDBOX`

## Bluesky

1. In Bluesky, open Settings, then Privacy and security, then App passwords.
2. Choose Add app password and give it a name such as Vocero.
3. Tick "Allow access to your direct messages" if you want to read and answer messages in Vocero.
4. Copy the password now, because Bluesky shows it only once.
5. Enter your handle and that app password in Vocero.

The link: [bsky.app/settings/app-passwords](https://bsky.app/settings/app-passwords)

- Posting is free and needs no approval.
- Bluesky only accepts video from accounts with a verified email address.
- Bluesky allows one text edit per post, within five minutes of publishing. This is still a beta feature.

## Mastodon

1. Enter your server, for example mastodon.social, and choose Connect.
2. Sign in on your server and choose Authorize.
3. If the consent screen cannot return to Vocero, open Preferences, then Development, then New application on your server instead.
4. Give it a name, keep read and write ticked, save it, open it and copy "Your access token".
5. Enter that token in Vocero together with the server.

The link: [joinmastodon.org/servers](https://joinmastodon.org/servers)

- Posting is free and needs no approval.
- Each server sets its own text limit. The usual limit is 500 characters, and links always count as 23.
- Mastodon does not report views or impressions.

## Google Business Profile

1. Check that you own or manage a Google Business Profile that has been verified and active for at least 60 days and has a website.
2. Open the Google Cloud console, create a project, and note its project number.
3. Fill in https://support.google.com/business/contact/api_default, choose "Application for Basic API Access", and wait for Google's email.
4. Once approved, enable the Google My Business API, My Business Account Management API, My Business Business Information API and Business Profile Performance API.
5. Open Google Auth Platform, choose Get started, and enter an app name and your email address.
6. Choose the Personal audience if only your own Google account will connect, or External for any other account.
7. Under Data access, add the scope https://www.googleapis.com/auth/business.manage
8. Under Clients, create a client of type Web application with this redirect URI: `https://your-address/connect/callback`
9. Copy the client ID and client secret into Vocero.

The link: [console.cloud.google.com/auth/clients](https://console.cloud.google.com/auth/clients)

- The API is free, but Google approves each Cloud project by hand. Until then its quota is 0 and nothing works.
- Every business location you manage connects as its own account.
- Google downloads the photo of a post from your server, so posts with a photo need a public HTTPS address. The API does not accept videos.
- Google reviews every post and can reject it after publishing. It allows 10 changes per minute on each profile.
- Google stopped reporting numbers for single posts in 2023. The account shows views, calls, direction requests and website clicks of the last 30 days.
- While the audience of your Google app is External and its publishing status is Testing, Google ends every connection after 7 days. Choose the Personal audience if you only connect your own Google account, or publish the app.

Variables: `VOCERO_GOOGLEBUSINESS_CLIENT_ID`, `VOCERO_GOOGLEBUSINESS_CLIENT_SECRET`

## Telegram

1. In Telegram, open @BotFather and send /newbot.
2. Choose a name and a username for the bot, then copy the token it gives you.
3. Open your channel or group, go to Administrators and add the bot with permission to post messages.
4. To get comments, also add the bot as an administrator of the discussion group linked to your channel.
5. Enter the token and the channel in Vocero.

The link: [t.me/BotFather](https://t.me/BotFather)

- Posting is free and needs no approval.
- Bots can send files of up to 50 MB and photos of up to 10 MB.
- With media, texts over 1024 characters are sent as a separate message, because Telegram captions end there.
- Telegram does not tell bots how many people saw or reacted to a post. Only the member count is available.
- Comments and messages arrive from the moment you connect. Telegram gives bots no access to older ones.
- Use one bot per channel. Telegram sends a bot's private messages to one place only.

## Discord

1. Quick way: in Discord, open the channel's settings, then Integrations, then Webhooks.
2. Choose New webhook, then Copy webhook URL, and enter it in Vocero.
3. Complete way: open the developer portal, choose New Application and open its Bot page.
4. Choose Reset Token and copy the token.
5. On the same page, turn on Message Content Intent so replies can be read.
6. Enter the token in Vocero. If the bot is not in your server yet, Vocero gives you the link to add it.

The link: [discord.com/developers/applications](https://discord.com/developers/applications)

- Posting is free and needs no approval.
- Files can have up to 20 MB each and 25 MB together.
- @everyone, @here and roles notify nobody unless you turn that on for the post.
- Webhooks can publish, edit and delete. Replies, reactions and member counts need a bot.

## Slack

1. Open the link below. It creates the Slack app with the right permissions already filled in.
2. Pick your workspace, choose Next and then Create.
3. Choose Install App, then install it in your workspace and allow it.
4. Open OAuth & Permissions, copy the Bot User OAuth Token and enter it in Vocero.
5. For a private channel, type /invite @Vocero in it first.
6. Quick way instead: turn on Incoming Webhooks in any Slack app, add one for your channel and enter its URL in Vocero.

The link: [api.slack.com/apps](https://api.slack.com/apps?new_app=1&manifest_yaml=display_information%3A%0A++name%3A+Vocero%0A++description%3A+Publishes+scheduled+posts+and+brings+the+replies+back%0Afeatures%3A%0A++bot_user%3A%0A++++display_name%3A+Vocero%0A++++always_online%3A+true%0Aoauth_config%3A%0A++scopes%3A%0A++++bot%3A%0A++++++-+chat%3Awrite%0A++++++-+chat%3Awrite.public%0A++++++-+chat%3Awrite.customize%0A++++++-+files%3Awrite%0A++++++-+files%3Aread%0A++++++-+channels%3Aread%0A++++++-+channels%3Ajoin%0A++++++-+channels%3Ahistory%0A++++++-+groups%3Aread%0A++++++-+groups%3Ahistory%0A++++++-+reactions%3Aread%0A++++++-+reactions%3Awrite%0A++++++-+users%3Aread%0Asettings%3A%0A++org_deploy_enabled%3A+false%0A++socket_mode_enabled%3A+false%0A++token_rotation_enabled%3A+false%0A)

- Posting is free and needs no approval.
- An incoming webhook cannot send files, delete, edit or read replies. A bot token can.
- Slack does not report how many people saw a message.
