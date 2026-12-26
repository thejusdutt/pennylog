#!/bin/sh
# round.sh start "name" "plan" "prediction" minutes | round.sh end "result" "bugs and how found" "change to method"
cd "$(dirname "$0")" || exit 1
case $1 in
start)
	date +%s >.round
	echo "$5" >>.round
	printf '\n### %s\n\n- Plan: %s\n- Predicted: %s, %s min\n' "$2" "$3" "$4" "$5" >>docs/self.md ;;
end)
	s=$(head -1 .round); m=$(( ($(date +%s) - s + 30) / 60 ))
	printf -- '- Actual: %s\n- Took: %s min (predicted %s)\n- Bugs: %s\n- Method: %s\n' "$2" "$m" "$(tail -1 .round)" "$3" "$4" >>docs/self.md
	rm .round ;;
esac
