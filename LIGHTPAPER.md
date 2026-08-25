# Floor on Elysium

The stock bounced on Friday. Your collateral sold on Tuesday.

You borrowed because you wanted cash and still liked the trade. Then one ugly print made the decision for you. By the time the market agreed with you, you were already out.

**A seven-day loan should give you seven days.** Floor is a prototype for borrowing stablecoins against tokenized stocks on Elysium. Before a loan funds, Floor buys a put sized to the collateral and timed to the loan's expiry. The borrower pays the premium out of the advance. In return, a price drop alone can't force a sale during the term. Repay on time and get the collateral back, upside included.

You pick the strike from the puts you can actually buy. That choice determines how much protection you pay for and helps determine how much you can borrow. The quote tells you what lands in your wallet today and what you owe at maturity.

## What the premium buys

Say a stock starts the week at \$100. It trades at \$70 on Tuesday and closes Friday at \$95. If your lender sells your collateral at \$75, Friday's recovery belongs to whoever bought it. With a Floor loan due Friday, you can ride out Tuesday and repay as planned. A \$90 put would expire without paying. The premium still did its job. It bought protection that made it possible for the lender to give you the full term.

Now suppose the stock is still at \$70 when the put expires. A \$90 strike means the put owes \$20 per share. Sell the token for \$70 and collect that \$20, and there is \$90 in cash per share for the position. That is where the floor comes from. The strike is the reference for the hedge payoff. A real buyer and a paying counterparty are what turn it into cash.

For some borrowers, paying for the term is worth more than shaving a few points off the lending rate. Imagine you need cash for a week while another trade settles. Selling the shares now gives up the next week's upside. Borrowing against them with a liquidation trigger lets a bad afternoon make the same decision. A put-backed loan gives you a third choice and tells you its price before you take it.

## How much hits your wallet?

A higher strike covers more kinds of selloff. A \$95 put pays something if the stock finishes at \$92, where a \$90 put pays nothing. In a deeper crash, both pay, and the higher strike pays more. That gives the lender room to advance more against the same shares. It also gives the options desk a reason to charge you more.

Say the next strike up lets you borrow roughly \$475 more. If that put costs \$200 more, you come out about \$275 ahead in cash. If it costs \$550 more, you get a bigger loan and about \$75 less in your wallet. **Higher LTV, smaller wire.**

Options are a particularly good place to learn the difference between a screen price and your price. A market maker can offer a tight quote for a small trade and charge quite a bit more to cover your whole position. When everyone wants crash protection, the premium also reflects how scarce it is to find someone willing to sell it. A rich quote tells you what protection costs at that moment. It doesn't tell you a crash is coming.

That's the value of quoting the credit and the hedge together. You can look at two strikes and decide whether the extra protection is worth the cash it costs you. If there isn't a put available at a workable price for the size and term, the loan doesn't fund.

## Where the lender gets paid

Put up 100 tokens worth \$100 each and choose the \$90 strike. Suppose you're offered a seven-day loan with \$8,500 in principal and a \$125 hedge premium. You get **\$8,375 today**. At 10% simple annual interest you owe **\$8,516.30 in seven days**. The interest is \$16.30. Most of the cost of this particular loan is the put. Quoting the annual interest rate alone would miss what you're actually paying.

The lender earns the interest and gets a matched hedge before putting principal at risk. If the stock falls and the borrower doesn't repay, the put can deliver cash while the collateral is losing value. That's a better starting point than counting on a buyer showing up at your liquidation level in the middle of a selloff.

The lender still needs the sale and the settlement to clear. Suppose the stock settles at \$60 and the borrower defaults. The option owes \$3,000, but only \$2,400 is recovered. The tokens fetch \$5,400 in a thin market. That leaves the lender with \$7,800 and a \$700 principal loss. A buffer is there to absorb some of that gap. Here it isn't enough. And even a put that pays in full next week can't cover a cash need today.

In the prototype design, the put is bought and settled outside the lending contracts. The contracts rely on signed reports about those events. A signature tells you who vouched for the trade. The lender still needs the hedge to exist and the cash to arrive. When bids disappear and hedge settlement slows in the same selloff, those risks compound.

## The bet

Floor's bet is that borrowers will pay a visible premium to keep their position through a bad tape, and that lenders can finance that trade when the hedge is executable and the remaining risks are worth the interest. Both sides can see the deal before the loan funds.

Pick a strike. See what it costs to keep the trade on.
